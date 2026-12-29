package studio_test

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/studio"
)

// hmsService stands in for Bambu's error service and keeps what it was asked. A
// redirect to location replaces the answers when it is set.
type hmsService struct {
	texts, actions, location string
	asked                    []*http.Request
}

func (s *hmsService) RoundTrip(r *http.Request) (*http.Response, error) {
	s.asked = append(s.asked, r.Clone(r.Context()))

	status, body, header := http.StatusOK, s.actions, http.Header{}
	if r.URL.Path == "/query.php" {
		body = s.texts
	}

	if s.location != "" {
		status = http.StatusFound
		header.Set("Location", s.location)
	}

	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

const (
	textsBody = `{"result":0,"t":1,"ver":202601010000,"data":{` +
		`"device_hms":{"ver":1,"en":[{"ecode":"0500400300000001","intro":"downloaded text"}]},` +
		`"device_error":{"ver":1,"en":[{"ecode":"05004003","intro":"downloaded error"}]}}}`
	actionsBody = `{"result":0,"t":1,"ver":202601010000,"data":[{"ecode":"05004003","device":"00M","actions":[2,8]}]}`
)

func TestFetchErrors_SavesWhatStudioReads(t *testing.T) {
	t.Parallel()

	service := &hmsService{texts: textsBody, actions: actionsBody}
	dir := filepath.Join(t.TempDir(), "errors")

	got, err := studio.FetchErrors(t.Context(), &http.Client{Transport: service}, "00M", "en", dir)
	if err != nil {
		t.Fatal(err)
	}

	if want := (studio.Fetched{Texts: 2, Actions: 1}); got != want {
		t.Errorf("fetched = %+v, want %+v", got, want)
	}

	// Only the series and the language are sent.
	var urls []string

	for _, r := range service.asked {
		urls = append(urls, r.Method+" "+r.URL.String())

		if len(r.Cookies()) != 0 || r.Header.Get("Authorization") != "" || r.Header.Get("User-Agent") != "bambu-mcp" || r.Body != nil {
			t.Errorf("request = %v", r.Header)
		}
	}

	want := []string{
		"GET https://e.bambulab.com/query.php?d=00M&lang=en",
		"GET https://e.bambulab.com/hms/GetActionImage.php?d=00M",
	}
	if !slices.Equal(urls, want) {
		t.Errorf("asked %q, want %q", urls, want)
	}

	s := newEnv(t).studio(t, studio.WithErrorDir(dir))

	text, err := s.ErrorText("0500400300000001", "00M00A000000001", "")
	if err != nil || text.Text != "downloaded text" {
		t.Errorf("text = %+v, %v", text, err)
	}

	actions, err := s.ErrorActions(0x05004003, "00M00A000000001")
	if err != nil || !slices.Equal(actions, []int{2, 8}) {
		t.Errorf("actions = %v, %v", actions, err)
	}
}

// Nothing of a refused download is kept, nothing is asked of another host, and
// the series and language, which become part of the request and of the file
// names, cannot leave their place in either.
func TestFetchErrors_Refuses(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		service          hmsService
		series, language string
		want             error
		says             string
	}{
		"no texts":                      {service: hmsService{texts: `{"result":0,"ver":1,"data":{"device_hms":{"en":[]}}}`}, want: studio.ErrDownload},
		"damaged actions":               {service: hmsService{texts: textsBody, actions: `{"result":0,"ver":1,"data":{}}`}, want: studio.ErrDownload},
		"sent to plain HTTP":            {service: hmsService{location: "http://e.bambulab.com/x"}, want: studio.ErrDownload, says: "redirect"},
		"sent to another host":          {service: hmsService{location: "https://example.com/x"}, want: studio.ErrDownload, says: "redirect"},
		"series that leaves the folder": {series: "../", want: studio.ErrInvalidRequest},
		"language that adds a query":    {language: "en&x=1", want: studio.ErrInvalidRequest},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "errors")
			series, language := tt.series, tt.language

			if series == "" {
				series = "00M"
			}

			if language == "" {
				language = "en"
			}

			_, err := studio.FetchErrors(t.Context(), &http.Client{Transport: &tt.service}, series, language, dir)
			if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("error = %v, want %v saying %q", err, tt.want, tt.says)
			}

			if entries, err := os.ReadDir(dir); err == nil && len(entries) != 0 {
				t.Errorf("saved %v", entries)
			}

			if tt.want == studio.ErrInvalidRequest && len(tt.service.asked) != 0 {
				t.Errorf("sent %d requests", len(tt.service.asked))
			}

			for _, r := range tt.service.asked {
				if r.URL.Host != "e.bambulab.com" || r.URL.Scheme != "https" {
					t.Errorf("asked %s", r.URL)
				}
			}
		})
	}
}
