package cli

import (
	"slices"
	"testing"
	"time"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// A command that changes the printers file waits for another process that is
// changing it, and changes what that one left.
func TestPrintersFile_UpdatesWaitForTheLock(t *testing.T) {
	h := newHarness(t)
	h.fake(serialP2S)
	h.addPrinter(config.Printer{Name: "old", Host: "127.0.0.1", Serial: serialA1}, accessCode)
	h.pipe(accessCode + "\n")

	unlock, err := config.Lock(t.Context(), h.path)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan int, 1)

	go func() { done <- h.run(setupArgs()...) }()

	select {
	case code := <-done:
		t.Fatalf("did not wait: exit %d, %s", code, h.stderr.String())
	case <-time.After(500 * time.Millisecond):
	}

	// What the holder of the lock saves must survive.
	h.addPrinter(config.Printer{Name: "other", Host: "127.0.0.1", Serial: "09400A000000001"}, "")

	if err := unlock(); err != nil {
		t.Fatal(err)
	}

	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("exit %d: %s", code, h.stderr.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting after the lock was released")
	}

	if got := h.names(); !slices.Equal(got, []string{"old", "other", "desk"}) {
		t.Errorf("printers = %v", got)
	}
}
