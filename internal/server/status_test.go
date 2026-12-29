package server

// The status of the printers and the connections to them.

import (
	"testing"

	"github.com/sivchari/bambu/bambutest"

	"github.com/sivchari/bambu-mcp/internal/config"
)

type statusOutput struct {
	Printers []printerView `json:"printers"`
}

func TestReadingTools_Answer(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{}, idleP2S())

	var printers listPrintersOutput
	h.ok("list_printers", j{}, &printers)

	if len(printers.Printers) != 1 || printers.Printers[0].Name != "desk" || printers.Printers[0].Model != "P2S" {
		t.Errorf("printers = %+v", printers.Printers)
	}

	var presets listPresetsOutput
	h.ok("list_presets", j{"printer": "desk", "kind": "process"}, &presets)

	if len(presets.Presets) != 1 || presets.Presets[0].Name != "Standard 0.4" {
		t.Errorf("presets = %+v", presets.Presets)
	}

	var file inspectOutput
	h.ok("inspect_3mf", j{"path": write3MF(t, "cube.gcode.3mf", p2sSpec())}, &file)

	if !file.Sliced || file.PrinterModel != "Bambu Lab P2S" || len(file.Plates) != 1 {
		t.Errorf("file = %+v", file)
	}
}

// A device that cannot prove to be the printer gets no access code, and one
// printer that fails does not hide the others.
func TestPrinterStatus_FailingPrinters(t *testing.T) {
	t.Parallel()

	failing := func(name, serial string, change func(*bambutest.Printer)) fakeSpec {
		return fakeSpec{name: name, serial: serial, opts: []func(*bambutest.Printer){change}}
	}
	h := newHarness(t, harnessConfig{entries: []config.Printer{{Name: "gone", Host: "127.0.0.1", Serial: "01S00A000000001"}}},
		idleP2S(),
		failing("locked", a1Serial, func(p *bambutest.Printer) { p.AccessCode = "other" }),
		failing("impostor", h2dSerial, func(p *bambutest.Printer) { p.CertificateName = "09400A999999999" }),
		failing("stranger", x1cSerial, func(p *bambutest.Printer) { p.UntrustedCertificate = true }))

	got := map[string]printerView{}
	for _, p := range h.printers() {
		got[p.Name] = p
	}

	if got["desk"].State != "IDLE" || got["desk"].Error != "" {
		t.Errorf("desk = %+v", got["desk"])
	}

	for name, want := range map[string]string{
		"gone": "unreachable", "locked": "access code", "impostor": "certificate",
		"stranger": "could not be traced to a trusted authority",
	} {
		contains(t, got[name].Error, want)
	}

	for _, name := range []string{"impostor", "stranger"} {
		if len(h.fakes[name].Credentials()) != 0 {
			t.Errorf("the access code went to the %s", name)
		}
	}

	h.wantRefusal("printer_status", j{"printer": "nope"}, "nope", "desk")
}
