package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/discovery"

	"github.com/sivchari/bambu-mcp/internal/config"
)

const defaultListen = 10 * time.Second

type setupFlags struct {
	config, name, host, serial, model string
	stdinCode, yes                    bool
	listen                            time.Duration
}

func (a *app) parseSetup(args []string) (setupFlags, error) {
	var f setupFlags

	fs := a.flagSet("setup")
	fs.StringVar(&f.config, "config", "", "")
	fs.StringVar(&f.name, "name", "", "")
	fs.StringVar(&f.host, "host", "", "")
	fs.StringVar(&f.serial, "serial", "", "")
	fs.StringVar(&f.model, "model", "", "")
	fs.BoolVar(&f.stdinCode, "stdin-code", false, "")
	fs.BoolVar(&f.yes, "yes", false, "")
	fs.DurationVar(&f.listen, "listen", defaultListen, "")

	if err := a.parseFlags(fs, args); err != nil {
		return f, err
	}

	switch {
	case f.stdinCode && a.Terminal != nil:
		return f, usagef("setup: --stdin-code reads the access code from a pipe; leave it out on a terminal")
	case !f.stdinCode && a.Terminal == nil:
		return f, usagef("setup: stdin is not a terminal; pipe the access code and add --stdin-code " +
			"with --name, --host and --serial")
	case f.stdinCode && (f.name == "" || f.host == "" || f.serial == ""):
		return f, usagef("setup: --stdin-code leaves no way to ask; give --name, --host and --serial")
	case f.listen <= 0:
		return f, usagef("setup: --listen must be positive")
	}

	if f.model != "" {
		m, ok := bambu.LookupModel(f.model)
		if !ok {
			return f, usagef("setup: unknown model %q; known models: %s", f.model, modelNames())
		}

		f.model = m.ID
	}

	// Serial numbers are upper case, and the certificate is compared exactly.
	f.serial = strings.ToUpper(f.serial)

	path, err := a.configPath(f.config)
	f.config = path

	return f, err
}

func modelNames() string {
	var names []string
	for _, m := range bambu.Models() {
		names = append(names, m.Name)
	}

	return strings.Join(names, ", ")
}

// setup asks for a printer and its access code, tries them, and saves them.
// Nothing is written before the last step.
func (a *app) setup(ctx context.Context, args []string) error {
	f, err := a.parseSetup(args)
	if err != nil {
		return err
	}

	file, err := config.Load(f.config)
	if err != nil {
		return fmt.Errorf("%w; fix or move that file first", err)
	}

	target, err := a.target(ctx, f, file)
	if err != nil {
		return err
	}

	p, err := a.entry(ctx, f, file, target)
	if err != nil {
		return err
	}

	code, err := a.readCode(ctx, f.stdinCode)
	if err != nil {
		return err
	}

	if err := a.tryConnection(ctx, f, p, code); err != nil {
		return err
	}

	// An interrupt before the first write leaves everything as it was.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("setup: %w", err)
	}

	return locked(ctx, f.config, func() error { return a.store(f.config, p, code) })
}

// target returns the address, serial number and model of the printer to add,
// from the flags, the announcements on the LAN and questions.
func (a *app) target(ctx context.Context, f setupFlags, file *config.File) (discovery.Announcement, error) {
	target := discovery.Announcement{Host: f.host, Serial: f.serial}

	if target.Host == "" || target.Serial == "" {
		found, err := a.search(ctx, f, file)
		if err != nil {
			return target, err
		}

		if found != nil {
			target = *found
			// What the user said outweighs what was announced.
			target.Host = cmp.Or(f.host, target.Host)
		}
	}

	manual := target.Host == "" || target.Serial == ""

	if target.Host == "" {
		host, err := a.askValid(ctx, "Host or IP address: ", func(s string) error {
			return config.Printer{Name: "x", Host: s, Serial: "x"}.Validate()
		})
		if err != nil {
			return target, err
		}

		target.Host = host
	}

	if target.Serial == "" {
		serial, err := a.askValid(ctx, "Serial number (on the printer's screen, under device information): ",
			func(s string) error { return config.Printer{Name: "x", Host: "x", Serial: s}.Validate() })
		if err != nil {
			return target, err
		}

		target.Serial = strings.ToUpper(serial)
	}

	if f.model != "" {
		target.ModelID = f.model

		return target, nil
	}

	if !manual || target.ModelID != "" {
		return target, nil
	}

	prompt := "Model (Enter to derive it from the serial number): "
	if m, ok := bambu.ModelBySerial(target.Serial); ok {
		prompt = fmt.Sprintf("Model (Enter for %s, from the serial number): ", m.Name)
	}

	for {
		answer, err := a.ask(ctx, prompt)
		if err != nil || answer == "" {
			return target, err
		}

		if m, ok := bambu.LookupModel(answer); ok {
			target.ModelID = m.ID

			return target, nil
		}

		a.printf("Unknown model. Known models: %s\n", modelNames())
	}
}

// search listens for announcements and lets the user pick one. It returns nil
// when the details are to be typed.
func (a *app) search(ctx context.Context, f setupFlags, file *config.File) (*discovery.Announcement, error) {
	a.printf("Waiting %s for printers to announce themselves...\n", f.listen)

	listenCtx, cancel := context.WithTimeout(ctx, f.listen)
	defer cancel()

	all, unavailable, err := a.discover(listenCtx)

	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("setup: %w", ctxErr)
	}

	var found []discovery.Announcement

	for _, p := range all {
		if (f.host == "" || p.Host == f.host) && (f.serial == "" || strings.EqualFold(p.Serial, f.serial)) {
			found = append(found, p)
		}
	}

	if len(found) == 0 {
		if len(all) > 0 {
			a.printf("None of the announced printers has that host or serial number.\n")
		} else {
			a.printf("Nothing was heard. A printer announces itself only while it is on, and only within its own network.\n")
		}

		for _, reason := range append(unavailable, err) {
			if reason != nil {
				a.printf("Listening was limited: %v\n", reason)
			}
		}

		return nil, nil
	}

	// A flag that matches one printer has made the choice.
	if (f.host != "" || f.serial != "") && len(found) == 1 {
		a.printf("Found %s\n", describe(found[0], file))

		return &found[0], nil
	}

	for i, p := range found {
		a.printf("  %d) %s\n", i+1, describe(p, file))
	}

	for {
		answer, err := a.ask(ctx, fmt.Sprintf("Which of them (1-%d)? Press Enter to type its data instead: ", len(found)))
		if err != nil || answer == "" {
			return nil, err
		}

		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(found) {
			return &found[n-1], nil
		}

		a.printf("Type one of the numbers 1 to %d, or nothing.\n", len(found))
	}
}

func describe(p discovery.Announcement, file *config.File) string {
	name := bambu.ModelOf(&bambu.Printer{Model: p.ModelID, Serial: p.Serial}).Name
	s := fmt.Sprintf("%s  %s  %s  serial %s", p.Name, name, p.Host, p.Serial)

	if i := slices.IndexFunc(file.Printers, func(c config.Printer) bool { return c.Serial == p.Serial }); i >= 0 {
		s += fmt.Sprintf("  (configured as %q)", file.Printers[i].Name)
	}

	return strings.TrimSpace(s)
}

// entry completes the printers file entry: it asks for the name and settles
// conflicts with configured printers before the access code is asked for.
func (a *app) entry(ctx context.Context, f setupFlags, file *config.File, target discovery.Announcement) (config.Printer, error) {
	var (
		p        config.Printer
		replaced *config.Printer
	)

	// A typed name that another printer uses is asked for again.
	for {
		p = config.Printer{Name: f.name, Host: target.Host, Serial: target.Serial, Model: target.ModelID}

		if p.Name == "" {
			suggestion := suggestName(file, target)

			name, err := a.ask(ctx, fmt.Sprintf("Name for this printer [%s]: ", suggestion))
			if err != nil {
				return p, err
			}

			p.Name = cmp.Or(name, suggestion)
		}

		var err error
		if p, replaced, err = withPrinter(&config.File{Printers: slices.Clone(file.Printers)}, p); err == nil {
			break
		}

		switch {
		case !errors.Is(err, config.ErrDuplicateName):
			return p, err
		case f.name != "":
			return p, fmt.Errorf("%w; choose another name, or run \"bambu-mcp remove\" for the other printer first", err)
		}

		a.printf("%v; choose another name.\n", err)
	}

	if p.Insecure {
		a.warnf("Warning: certificate verification is off for this printer (\"insecure\" in the printers file).\n")
	}

	if replaced == nil || f.yes {
		return p, nil
	}

	if f.stdinCode {
		return p, fmt.Errorf("serial %s is already configured as %q; add --yes to replace it", p.Serial, replaced.Name)
	}

	ok, err := a.confirm(ctx, fmt.Sprintf("Serial %s is already configured as %q. Replace that entry?", p.Serial, replaced.Name))
	if err != nil {
		return p, err
	}

	if !ok {
		return p, errors.New("nothing was changed")
	}

	return p, nil
}

// suggestName returns the name the printer already has, or a free one.
func suggestName(file *config.File, target discovery.Announcement) string {
	if i := slices.IndexFunc(file.Printers, func(p config.Printer) bool { return p.Serial == target.Serial }); i >= 0 {
		return file.Printers[i].Name
	}

	base := target.Name
	if base == "" {
		base = "printer"

		if m := bambu.ModelOf(&bambu.Printer{Model: target.ModelID, Serial: target.Serial}); m.Known() {
			base = strings.ToLower(strings.ReplaceAll(m.Name, " ", "-"))
		}
	}

	name := base
	for i := 2; ; i++ {
		// Add knows which names count as the same.
		trial := &config.File{Printers: slices.Clone(file.Printers)}
		if !errors.Is(trial.Add(config.Printer{Name: name, Host: "x", Serial: "x"}), config.ErrDuplicateName) {
			return name
		}

		name = fmt.Sprintf("%s-%d", base, i)
	}
}

// withPrinter puts p into file, in place of an entry with the same serial
// number, and returns the entry as put there and the one it replaced. Settings
// of the replaced entry that setup does not ask for are kept. file is unchanged
// on error.
func withPrinter(file *config.File, p config.Printer) (config.Printer, *config.Printer, error) {
	i := slices.IndexFunc(file.Printers, func(q config.Printer) bool { return q.Serial == p.Serial })
	if i < 0 {
		if err := file.Add(p); err != nil {
			return p, nil, fmt.Errorf("add printer: %w", err)
		}

		return p, nil, nil
	}

	old := file.Printers[i]
	others := &config.File{Printers: slices.Delete(slices.Clone(file.Printers), i, i+1)}

	p.Insecure = old.Insecure
	p.Model = cmp.Or(p.Model, old.Model)

	if err := others.Add(p); err != nil {
		return p, &old, fmt.Errorf("add printer: %w", err)
	}

	file.Printers[i] = p

	return p, &old, nil
}

func (a *app) readCode(ctx context.Context, piped bool) (bambu.AccessCode, error) {
	var (
		code string
		err  error
	)

	if piped {
		code, err = readLine(ctx, a.Stdin)
	} else {
		a.printf("Access code (on the printer's screen with the LAN Only settings; typing is hidden): ")

		code, err = a.Terminal.ReadSecret(ctx)

		a.printf("\n")
	}

	code = strings.TrimSpace(code)
	if code == "" {
		return bambu.AccessCode{}, errors.Join(errors.New("no access code was given; nothing was saved"), err)
	}

	if err != nil {
		return bambu.AccessCode{}, fmt.Errorf("read the access code: %w", err)
	}

	return bambu.NewAccessCode(code), nil
}

// tryConnection reads the printer's status. After a failure it returns nil only
// when the user, asked on a terminal, wants the printer saved anyway: without a
// question nobody can tell a mistyped access code from a printer that is off,
// and saving would replace an entry that may work.
func (a *app) tryConnection(ctx context.Context, f setupFlags, p config.Printer, code bambu.AccessCode) error {
	a.printf("Testing the connection to %s (status only)...\n", p.Host)

	m, status, err := a.readStatus(ctx, p, code)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("setup: %w", ctxErr)
	}

	if err == nil {
		a.printf("Connected: %s, state %s, firmware %s.\n", m.Name, status.State, cmp.Or(printable(status.FirmwareVersion), "unknown"))

		if !m.Known() {
			a.printf("This model is not known, so the server will only read from it.\n")
		}

		if status.DeveloperMode == bambu.DeveloperModeOff {
			a.printf("%s\n", developerModeOffText)
		}

		return nil
	}

	if f.yes || f.stdinCode {
		return fmt.Errorf("nothing was saved because the connection test failed. %s", explain(err))
	}

	a.printf("The test failed. %s\n", explain(err))

	ok, err := a.confirm(ctx, "The printer can still be saved as entered. Do that?")
	if err != nil {
		return err
	}

	if !ok {
		return errors.New("nothing was saved")
	}

	return nil
}

// locked runs a change of the printers file while no other process changes it.
func locked(ctx context.Context, path string, change func() error) error {
	unlock, err := config.Lock(ctx, path)
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}

	return errors.Join(change(), unlock())
}

// store saves the access code, then the printer, and says what was saved. When
// the second write fails, the first is undone. Where the keychain does not take
// the code, the printer is saved without it.
func (a *app) store(path string, p config.Printer, code bambu.AccessCode) error {
	// Loaded again: the file may have changed while questions were answered.
	file, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("nothing was saved: %w", err)
	}

	p, _, err = withPrinter(file, p)
	if err != nil {
		return fmt.Errorf("nothing was saved: %w", err)
	}

	previous, found, err := config.StoredAccessCode(p.Serial)
	if err == nil {
		err = config.SetAccessCode(p.Serial, code)
	}

	if err != nil {
		if saveErr := a.saveFile(file, path); saveErr != nil {
			return fmt.Errorf("nothing was saved: %w", errors.Join(saveErr, err))
		}

		a.printf("Saved %q to %s, but not its access code: %v\nSet %s to the code in the environment of the MCP "+
			"server and of \"bambu-mcp check\".\n", p.Name, path, err, config.AccessCodeEnv(p.Name))

		return nil
	}

	if err := a.saveFile(file, path); err != nil {
		var undo error
		if found {
			undo = config.SetAccessCode(p.Serial, previous)
		} else {
			undo = config.DeleteAccessCode(p.Serial)
		}

		if undo != nil {
			return fmt.Errorf("the printer was not saved: %w; the access code stayed in the keychain "+
				"under service %q, account %s: %w", err, config.KeychainService, p.Serial, undo)
		}

		return fmt.Errorf("nothing was saved: %w", err)
	}

	a.printf("Saved %q to %s; its access code is in the keychain.\nRun \"bambu-mcp check\" to verify the setup.\n",
		p.Name, path)

	return nil
}

// ask prints a question and reads the answer.
func (a *app) ask(ctx context.Context, question string) (string, error) {
	a.printf("%s", question)

	answer, err := readLine(ctx, a.Stdin)
	if err != nil {
		return "", fmt.Errorf("no answer: %w", err)
	}

	return answer, nil
}

// askValid asks until validate accepts the answer.
func (a *app) askValid(ctx context.Context, question string, validate func(string) error) (string, error) {
	for {
		answer, err := a.ask(ctx, question)
		if err != nil {
			return "", err
		}

		if err := validate(answer); err != nil {
			a.printf("%v\n", err)

			continue
		}

		return answer, nil
	}
}

// confirm asks a question whose default answer is no.
func (a *app) confirm(ctx context.Context, question string) (bool, error) {
	answer, err := a.ask(ctx, question+" [y/N]: ")
	if err != nil {
		return false, err
	}

	return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"), nil
}
