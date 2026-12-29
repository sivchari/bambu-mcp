package studio

// Bambu Studio downloads the error texts and recovery actions of a printer's
// series when it meets one. This file asks the same service, only on demand.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// errorHost is the host Bambu Studio asks (HMS.cpp, AppConfig.cpp).
	errorHost    = "e.bambulab.com"
	maxRedirects = 5
)

// Fetched says what [FetchErrors] saved.
type Fetched struct {
	Texts int
	// Actions is how many errors have recovery actions.
	Actions int
}

// DefaultErrorDir returns the folder in the user's cache for downloaded error
// data.
func DefaultErrorDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("studio: %w", err)
	}

	return filepath.Join(cache, "bambu-mcp", "hms"), nil
}

// FetchErrors downloads the error texts and recovery actions of one printer
// series, the first three characters of a serial number, and saves them in dir,
// where [WithErrorDir] finds them.
//
// Only the series and the language are sent, over HTTPS to e.bambulab.com. A
// nil client means [http.DefaultClient]; its cookies are not used. Nothing is
// saved unless everything downloaded is usable.
func FetchErrors(ctx context.Context, client *http.Client, series, language, dir string) (Fetched, error) {
	var out Fetched

	if !seriesPattern.MatchString(series) {
		return out, invalidf("series %q is not the first three characters of a serial number", series)
	}

	if !languagePattern.MatchString(language) {
		return out, invalidf("language %q", language)
	}

	texts, err := download(ctx, client, "/query.php", url.Values{"lang": {language}, "d": {series}})
	if err != nil {
		return out, err
	}

	parsed, ok := parseHMS(texts, language)
	for _, byCode := range parsed.texts {
		out.Texts += len(byCode)
	}

	if !ok || out.Texts == 0 {
		return out, fmt.Errorf("%w: the answer has no texts in %q for this series", ErrDownload, language)
	}

	actions, err := download(ctx, client, "/hms/GetActionImage.php", url.Values{"d": {series}})
	if err != nil {
		return out, err
	}

	var listed struct {
		Data []struct {
			Code    string `json:"ecode"`
			Actions []int  `json:"actions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(actions, &listed); err != nil {
		return out, fmt.Errorf("%w: the actions are not the expected JSON: %w", ErrDownload, err)
	}

	for _, e := range listed.Data {
		if e.Code == "" {
			return out, fmt.Errorf("%w: an action names no error", ErrDownload)
		}
	}

	out.Actions = len(listed.Data)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return out, fmt.Errorf("studio: %w", err)
	}

	if err := replaceFile(filepath.Join(dir, "hms_"+language+"_"+series+".json"), texts); err != nil {
		return out, err
	}

	if out.Actions > 0 {
		return out, replaceFile(filepath.Join(dir, "hms_action_"+series+".json"), actions)
	}

	return out, nil
}

func download(ctx context.Context, client *http.Client, path string, query url.Values) (_ []byte, err error) {
	var own http.Client
	if client != nil {
		own = *client
	}

	own.Jar = nil
	// A redirect must not take the request elsewhere.
	own.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.Host != errorHost || len(via) >= maxRedirects {
			return fmt.Errorf("refused a redirect to %q", req.URL.Redacted())
		}

		return nil
	}
	address := url.URL{Scheme: "https", Host: errorHost, Path: path, RawQuery: query.Encode()}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDownload, err)
	}

	req.Body = nil
	req.Header.Set("User-Agent", "bambu-mcp")

	resp, err := own.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDownload, err)
	}

	defer func() { err = errors.Join(err, resp.Body.Close()) }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s answered with status %d", ErrDownload, errorHost, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHMSFile+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDownload, err)
	}

	if len(data) > maxHMSFile {
		return nil, fmt.Errorf("%w: the answer is too large", ErrDownload)
	}

	// Every answer says whether it carries data (result 0), and of when.
	var reply struct {
		Result  *int  `json:"result"`
		Version int64 `json:"ver"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return nil, fmt.Errorf("%w: the answer is not the expected JSON: %w", ErrDownload, err)
	}

	if reply.Result == nil || *reply.Result != 0 || reply.Version <= 0 {
		return nil, fmt.Errorf("%w: the service gave no data for this series", ErrDownload)
	}

	// A version is a time, YYYYMMDDhhmm, in a zone that is not said, so a day
	// ahead is let pass. The newest copy of a text wins, so a version beyond
	// that would outrank Bambu Studio's own files until its date.
	latest, err := strconv.ParseInt(time.Now().UTC().Add(24*time.Hour).Format("200601021504"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDownload, err)
	}

	if reply.Version > latest {
		return nil, fmt.Errorf("%w: the data is dated in the future (ver %d)", ErrDownload, reply.Version)
	}

	return data, nil
}

// replaceFile writes data to path so that a reader sees the old or the new
// file, never a part of one.
func replaceFile(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return fmt.Errorf("studio: %w", err)
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()

	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("studio: writing %s: %w", path, err)
	}

	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("studio: %w", err)
	}

	return nil
}
