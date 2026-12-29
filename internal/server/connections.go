package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/files"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// pool keeps one connection per printer.
type pool[C interface {
	comparable
	io.Closer
}] struct {
	// idle is how long an unused connection is kept, without limit when zero.
	idle time.Duration
	// dead, when set, reports a connection that has ended.
	dead func(C) bool

	mu    sync.Mutex
	shut  bool
	slots map[string]*slot[C]
}

// slot is the connection of one printer. The token of lock guards the other
// fields; a channel, so that waiting for another call can be cancelled.
type slot[C interface {
	comparable
	io.Closer
}] struct {
	lock chan struct{}
	// client is zero while no connection is open, and serves what it was opened
	// for.
	client C
	serves served
	// dropped marks a slot that left the pool; it takes no new connection.
	dropped bool
	// uses counts the calls, so that an expiry that is overtaken by a call does
	// nothing.
	uses   int
	expiry *time.Timer
}

// served is what a connection is opened for.
type served struct {
	entry   config.Printer
	storage bambu.InternalStorage
}

var errShutDown = errors.New("server: the connection is being closed; try again")

// do runs use with the connection to the printer, dialing one if none is open. A
// connection that was kept from an earlier call and turns out to be gone is
// dialed again once, so use must be safe to repeat.
func (p *pool[C]) do(
	ctx context.Context, serves served, dial func(context.Context) (C, error), use func(C) error,
) error {
	p.mu.Lock()
	s := p.slots[serves.entry.Name]

	if s == nil {
		s = &slot[C]{lock: make(chan struct{}, 1)}
		p.slots[serves.entry.Name] = s
	}

	shut := p.shut
	p.mu.Unlock()

	if shut {
		return errShutDown
	}

	select {
	case s.lock <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("server: waiting for the connection: %w", ctx.Err())
	}

	defer func() { <-s.lock }()

	if s.dropped {
		return errShutDown
	}

	s.uses++
	if s.expiry != nil {
		s.expiry.Stop()
	}

	defer p.expireLater(s, s.uses)

	var none C

	kept := s.client != none && s.serves == serves && (p.dead == nil || !p.dead(s.client))
	if !kept {
		s.drop()
	}

	for {
		if s.client == none {
			client, err := dial(ctx)
			if err != nil {
				return err
			}

			s.client, s.serves = client, serves

			// close marks the pool before it takes the slots, so a connection that
			// was being opened meanwhile is not left behind.
			if p.closing() {
				s.drop()

				return errShutDown
			}
		}

		err := use(s.client)
		if !kept || !errors.Is(err, bambu.ErrUnreachable) || ctx.Err() != nil {
			return err
		}

		kept = false
		s.drop()
	}
}

func (p *pool[C]) closing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.shut
}

// expireLater closes the connection unless it is used again. The caller holds
// the slot.
func (p *pool[C]) expireLater(s *slot[C], use int) {
	if p.idle == 0 {
		return
	}

	s.expiry = time.AfterFunc(p.idle, func() {
		s.lock <- struct{}{}

		defer func() { <-s.lock }()

		if s.uses == use {
			s.drop()
		}
	})
}

// drop closes the connection. The caller holds the slot.
func (s *slot[C]) drop() {
	var none C
	if s.client != none {
		// Nothing is left unsent on a connection that is given up.
		_ = s.client.Close()
		s.client = none
	}
}

// discard closes the connection for good.
func (s *slot[C]) discard() {
	s.lock <- struct{}{}

	defer func() { <-s.lock }()

	s.dropped = true
	if s.expiry != nil {
		s.expiry.Stop()
	}

	s.drop()
}

// retain closes the connections of printers that are no longer configured.
func (p *pool[C]) retain(entries []config.Printer) {
	gone := map[string]*slot[C]{}

	p.mu.Lock()
	for name, s := range p.slots {
		if !slices.ContainsFunc(entries, func(e config.Printer) bool { return e.Name == name }) {
			gone[name] = s
			delete(p.slots, name)
		}
	}
	p.mu.Unlock()

	for _, s := range gone {
		s.discard()
	}
}

func (p *pool[C]) close() {
	p.mu.Lock()
	p.shut = true
	slots := p.slots
	p.slots = map[string]*slot[C]{}
	p.mu.Unlock()

	for _, s := range slots {
		s.discard()
	}
}

// configured reads the printers file, which may have changed since the last call.
func (c *core) configured() (*config.File, error) {
	file, err := config.Load(c.path)
	if err != nil {
		return nil, fmt.Errorf("the printers file cannot be read: %w", err)
	}

	c.pool.retain(file.Printers)

	return file, nil
}

// printerNamed returns the configured printer with that name, or the only one
// when name is empty.
func (c *core) printerNamed(name string) (config.Printer, error) {
	file, err := c.configured()
	if err != nil {
		return config.Printer{}, err
	}

	if len(file.Printers) == 0 {
		return config.Printer{}, fmt.Errorf("no printer is configured: ask the user to run \"bambu-mcp setup\" "+
			"in a terminal (the server reads %s)", c.path)
	}

	p, err := file.Get(name)
	if err != nil {
		names := make([]string, len(file.Printers))
		for i, f := range file.Printers {
			names[i] = f.Name
		}

		if name == "" {
			return config.Printer{}, fmt.Errorf("say which printer: %s", strings.Join(names, ", "))
		}

		return config.Printer{}, fmt.Errorf("no printer named %q; configured are %s", name, strings.Join(names, ", "))
	}

	if err := p.Validate(); err != nil {
		return config.Printer{}, fmt.Errorf("the printers file has a bad entry: %w", err)
	}

	return p, nil
}

func (c *core) accessCode(p config.Printer) (bambu.AccessCode, error) {
	code, err := c.hooks.accessCode(p)
	if err != nil {
		return bambu.AccessCode{}, c.explain(p, err)
	}

	c.secrets.add(code.Reveal())

	return code, nil
}

// device returns the printer as the library connects to it.
func (c *core) device(p config.Printer, code bambu.AccessCode) *bambu.Printer {
	device := p.Bambu(code)
	if c.hooks.printer != nil {
		c.hooks.printer(device)
	}

	return device
}

// client returns the open connection to the printer, making one if needed.
func (c *core) client(ctx context.Context, p config.Printer) (*bambu.Client, error) {
	var client *bambu.Client

	err := c.pool.do(ctx, served{entry: p}, func(ctx context.Context) (*bambu.Client, error) {
		code, err := c.accessCode(p)
		if err != nil {
			return nil, err
		}

		c.log.Debug("connecting", "printer", p.Name)

		dialed, err := bambu.Dial(ctx, c.device(p, code))
		if err != nil {
			return nil, err
		}

		// What happened since the last connection is unknown.
		c.jobs.gap(p.Name)

		go c.follow(p.Name, dialed)

		return dialed, nil
	}, func(open *bambu.Client) error {
		client = open

		return nil
	})
	if err != nil {
		return nil, c.explain(p, err)
	}

	return client, nil
}

// fresh returns the connection and a status the printer was just asked for.
func (c *core) fresh(ctx context.Context, p config.Printer) (*bambu.Client, bambu.Status, error) {
	client, err := c.client(ctx, p)
	if err != nil {
		return nil, bambu.Status{}, err
	}

	status, err := client.Refresh(ctx)
	if err != nil {
		return nil, bambu.Status{}, c.explain(p, err)
	}

	return client, status, nil
}

// files runs use with an FTPS session to the printer.
func (c *core) files(ctx context.Context, p config.Printer, use func(*files.Client) error) (err error) {
	code, err := c.accessCode(p)
	if err != nil {
		return err
	}

	client, err := files.Dial(ctx, c.device(p, code))
	if err != nil {
		return c.explain(p, err)
	}

	defer func() {
		if closeErr := client.Close(); closeErr != nil {
			c.log.Debug("closing the file session", "printer", p.Name, "error", closeErr)
		}
	}()

	return c.explain(p, use(client))
}
