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
	"time"
)

// Prefix marks the paths this package manages. Other paths are never touched. REQ-009-2
const Prefix = "cam/"

// PathName is the relay path of a camera.
func PathName(cameraID string) string { return Prefix + cameraID }

// Client talks to the MediaMTX control API (/v3).
type Client struct {
	BaseURL string // e.g. http://mediamtx:9997
	HTTP    *http.Client
}

// New creates a client with a 10 s timeout.
func New(baseURL string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// PathConf is the subset of a MediaMTX path configuration this package sets.
type PathConf struct {
	Name           string `json:"name,omitempty"`
	Source         string `json:"source"`
	SourceOnDemand bool   `json:"sourceOnDemand"`
	RTSPTransport  string `json:"rtspTransport,omitempty"`
}

func confFor(source string) PathConf {
	// Always-on pull over TCP: analytics reads continuously, and TCP survives lossy links.
	return PathConf{Source: source, SourceOnDemand: false, RTSPTransport: "tcp"}
}

// List returns the configured paths under Prefix: path name → source.
func (c *Client) List(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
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
				out[p.Name] = p.Source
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

// Sync makes the managed paths equal to want (camera ID → source URL). Idempotent. REQ-009-2
// It continues past individual path errors and returns the first one.
func (c *Client) Sync(ctx context.Context, want map[string]string) (Result, error) {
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
		name, src := PathName(id), want[id]
		cur, exists := have[name]
		switch {
		case !exists:
			err := c.do(ctx, http.MethodPost, "/v3/config/paths/add/"+name, confFor(src), nil)
			keep(err)
			if err == nil {
				res.Added = append(res.Added, name)
			}
		case cur != src:
			err := c.do(ctx, http.MethodPatch, "/v3/config/paths/patch/"+name, confFor(src), nil)
			keep(err)
			if err == nil {
				res.Patched = append(res.Patched, name)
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
