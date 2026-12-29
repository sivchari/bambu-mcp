package cli

import (
	"encoding/json"
	"testing"

	"github.com/sivchari/bambu/bambutest"
)

// The check command sends a printer nothing but status requests, gives a device
// that cannot prove to be the printer no access code, and repeats the code in
// neither form of the report.
func TestDiagnose(t *testing.T) {
	tests := map[string]struct {
		printer func(*bambutest.Printer)
		code    int
		// certificate and accessCode are what the report says of them.
		certificate, accessCode string
	}{
		"healthy": {printer: func(*bambutest.Printer) {}, certificate: "verified", accessCode: "accepted"},
		"certificate of another device": {
			printer: func(p *bambutest.Printer) { p.CertificateName = serialA1 },
			code:    exitFailure, certificate: "mismatch", accessCode: "not checked",
		},
		"certificate of an unknown authority": {
			printer: func(p *bambutest.Printer) { p.UntrustedCertificate = true },
			code:    exitFailure, certificate: "mismatch", accessCode: "not checked",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p2s := h.fake(serialP2S, tt.printer)
			h.addPrinter(deskPrinter, accessCode)

			if code := h.run("check", "--json"); code != tt.code {
				t.Errorf("exit = %d, want %d: %s%s", code, tt.code, &h.stdout, &h.stderr)
			}

			var r report
			if err := json.Unmarshal(h.stdout.Bytes(), &r); err != nil || len(r.Printers) != 1 {
				t.Fatalf("report = %v: %s", err, &h.stdout)
			}

			p := r.Printers[0]
			if r.OK != (tt.code == exitOK) || p.Reachable != "yes" || p.Certificate != tt.certificate || p.AccessCode != tt.accessCode {
				t.Errorf("ok = %v, printer = %+v", r.OK, p)
			}

			if code := h.run("check"); code != tt.code {
				t.Errorf("exit of the text report = %d, want %d", code, tt.code)
			}

			if tt.certificate != "verified" && len(p2s.Credentials()) != 0 {
				t.Error("the access code went to the device")
			}

			wantReadOnly(t, p2s)
			h.wantNoSecret()
		})
	}
}
