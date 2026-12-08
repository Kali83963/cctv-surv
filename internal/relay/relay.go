// Package relay keeps the MediaMTX relay's path configuration in step with the camera
// registry (SPEC-009, ADR-009). Each camera with a stream URL gets the path cam/<camera-id>.
package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"campusvision/internal/recording"
)

// Prefix marks the paths this package manages. Other paths are never touched. REQ-009-2
const Prefix = "cam/"

// PathName is the relay path of a camera.
func PathName(cameraID string) string { return Prefix + cameraID }

// Client talks to the MediaMTX control API (/v3).
type Client struct {
	BaseURL string // e.g. http://mediamtx:9997
	HTTP    *http.Client

	// MediaMTX redacts credentials when listing paths ("rtsp://<redacted>:<redacted>@host/..."),
	// so a credentialed source can never compare equal. applied remembers the exact source this
	// client last set per path; a redacted match plus an identical applied source means unchanged.
	mu      sync.Mutex
	applied map[string]string
}

// New creates a client with a 10 s timeout.
func New(baseURL string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), HTTP: &http.Client{Timeout: 10 * time.Second}, applied: map[string]string{}}
}

// withoutUserInfo removes "user:pass@" from a URL string without parsing it
// (redacted userinfo contains characters url.Parse rejects).
func withoutUserInfo(src string) string {
	scheme, rest, ok := strings.Cut(src, "://")
	if !ok {
		return src
	}
	authEnd := strings.IndexAny(rest, "/?#")
	if authEnd < 0 {
		authEnd = len(rest)
	}
	if at := strings.LastIndexByte(rest[:authEnd], '@'); at >= 0 {
		rest = rest[at+1:]
	}
	return scheme + "://" + rest
}

func (c *Client) unchanged(name, have, want string) bool {
	if have == want {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Contains(have, "<redacted>") && c.applied[name] == want && withoutUserInfo(have) == withoutUserInfo(want)
}

func (c *Client) remember(name, src string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.applied == nil {
		c.applied = map[string]string{}
	}
	if src == "" {
		delete(c.applied, name)
	} else {
		c.applied[name] = src
	}
}

// PathConf is the subset of a MediaMTX path configuration this package sets.
type PathConf struct {
	Name           string `json:"name,omitempty"`
	Source         string `json:"source"`
	SourceOnDemand bool   `json:"sourceOnDemand"`
	RTSPTransport  string `json:"rtspTransport,omitempty"`
	// Recording (SPEC-014 REQ-014-1): fMP4 by stream copy. MediaMTX's own deletion is off
	// (recordDeleteAfter 0): recorder-index owns retention (ADR-018 D4).
	Record                bool   `json:"record"`
	RecordPath            string `json:"recordPath,omitempty"`
	RecordFormat          string `json:"recordFormat,omitempty"`
	RecordPartDuration    string `json:"recordPartDuration,omitempty"`
	RecordSegmentDuration string `json:"recordSegmentDuration,omitempty"`
	RecordDeleteAfter     string `json:"recordDeleteAfter,omitempty"`
}

// Want is the desired state of one camera's path.
type Want struct {
	Source string // RTSP URL, possibly with credentials
	Record bool   // the camera's recording policy says record now
}

// Recording settings of every managed path (REQ-014-1).
const (
	RecordPath            = recording.PathTemplate
	RecordFormat          = recording.Format
	recordPartDuration    = "1s"
	recordSegmentDuration = "60s"
	recordDeleteAfter     = "0s"
)

func confFor(w Want) PathConf {
	// Always-on pull over TCP: analytics reads continuously, and TCP survives lossy links.
	return PathConf{Source: w.Source, SourceOnDemand: false, RTSPTransport: "tcp",
		Record: w.Record, RecordPath: RecordPath, RecordFormat: RecordFormat,
		RecordPartDuration: recordPartDuration, RecordSegmentDuration: recordSegmentDuration,
		RecordDeleteAfter: recordDeleteAfter}
}

// sameDuration compares MediaMTX durations ("60s" and "1m0s" are equal; "" is zero).
func sameDuration(a, b string) bool {
	if a == b {
		return true
	}
	parse := func(s string) (time.Duration, bool) {
		if s == "" {
			return 0, true
		}
		d, err := time.ParseDuration(s)
		return d, err == nil
	}
	x, ok1 := parse(a)
	y, ok2 := parse(b)
	return ok1 && ok2 && x == y
}

// recordingMatches reports whether a listed path already has the wanted recording settings.
func recordingMatches(have PathConf, w Want) bool {
	return have.Record == w.Record && have.RecordPath == RecordPath && have.RecordFormat == RecordFormat &&
		sameDuration(have.RecordPartDuration, recordPartDuration) &&
		sameDuration(have.RecordSegmentDuration, recordSegmentDuration) &&
		sameDuration(have.RecordDeleteAfter, recordDeleteAfter)
}

// List returns the configured paths under Prefix, by name.
func (c *Client) List(ctx context.Context) (map[string]PathConf, error) {
	out := map[string]PathConf{}
	for page := 0; ; page++ {
		var res struct {
			PageCount int        `json:"pageCount"`
			Items     []PathConf `json:"items"`
		}
		q := url.Values{"page": {fmt.Sprint(page)}, "itemsPerPage": {"500"}}
		if err := c.do(ctx, http.MethodGet, "/v3/config/paths/list?"+q.Encode(), nil, &res); err != nil {
			return nil, err
		}
		for _, p := range res.Items {
			if strings.HasPrefix(p.Name, Prefix) {
				out[p.Name] = p
			}
		}
		if page+1 >= res.PageCount {
			return out, nil
		}
	}
}

// Result counts what a Sync changed.
type Result struct {
	Added, Patched, Deleted []string
}

func (r Result) Changed() bool { return len(r.Added)+len(r.Patched)+len(r.Deleted) > 0 }

// Sync makes the managed paths equal to want (camera ID → source and recording). Idempotent.
// It continues past individual path errors and returns the first one. REQ-009-2, REQ-014-1
func (c *Client) Sync(ctx context.Context, want map[string]Want) (Result, error) {
	have, err := c.List(ctx)
	if err != nil {
		return Result{}, err
	}
	var res Result
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	ids := make([]string, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		name, w := PathName(id), want[id]
		cur, exists := have[name]
		switch {
		case !exists:
			err := c.do(ctx, http.MethodPost, "/v3/config/paths/add/"+name, confFor(w), nil)
			keep(err)
			if err == nil {
				res.Added = append(res.Added, name)
				c.remember(name, w.Source)
			}
		case !c.unchanged(name, cur.Source, w.Source) || !recordingMatches(cur, w):
			err := c.do(ctx, http.MethodPatch, "/v3/config/paths/patch/"+name, confFor(w), nil)
			keep(err)
			if err == nil {
				res.Patched = append(res.Patched, name)
				c.remember(name, w.Source)
			}
		}
	}
	names := make([]string, 0, len(have))
	for name := range have {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, ok := want[strings.TrimPrefix(name, Prefix)]; ok {
			continue
		}
		err := c.do(ctx, http.MethodDelete, "/v3/config/paths/delete/"+name, nil, nil)
		keep(err)
		if err == nil {
			res.Deleted = append(res.Deleted, name)
			c.remember(name, "")
		}
	}
	return res, firstErr
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		// The path name is safe to log; the request body (which may hold credentials) is not. REQ-008-5
		return fmt.Errorf("mediamtx %s %s: %s: %s", method, strings.SplitN(path, "?", 2)[0], resp.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
