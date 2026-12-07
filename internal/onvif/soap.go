// Package onvif is a minimal ONVIF client for camera onboarding (SPEC-008): WS-Discovery,
// a SOAP 1.2 client with WS-Security UsernameToken PasswordDigest, and a device probe.
// XML is matched by local element names, because vendors use inconsistent prefixes.
package onvif

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Fault is a SOAP fault returned by a device. REQ-008-4
type Fault struct {
	Code    string `xml:"Code>Value"`
	Subcode string `xml:"Code>Subcode>Value"`
	Reason  string `xml:"Reason>Text"`
	HTTP    int    `xml:"-"`
}

func (f *Fault) Error() string {
	r := strings.TrimSpace(f.Reason)
	if r == "" {
		r = "no reason given"
	}
	if f.Subcode != "" {
		return fmt.Sprintf("onvif fault %s: %s", localName(f.Subcode), r)
	}
	return "onvif fault: " + r
}

// Unauthorized reports whether the fault is an authentication failure.
func (f *Fault) Unauthorized() bool {
	return f.HTTP == http.StatusUnauthorized || strings.Contains(strings.ToLower(f.Subcode), "notauthorized")
}

func localName(s string) string {
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// Client calls ONVIF services. Username empty means unauthenticated calls.
type Client struct {
	HTTP     *http.Client
	Username string
	Password string
	// ClockOffset is device time minus local time, applied to the WS-Security Created stamp. REQ-008-2
	ClockOffset time.Duration
	now         func() time.Time // tests
}

// NewClient creates a client with a 10 s timeout.
func NewClient(username, password string) *Client {
	return &Client{HTTP: &http.Client{Timeout: 10 * time.Second}, Username: username, Password: password}
}

// PasswordDigest is Base64(SHA1(nonce ‖ created ‖ password)). REQ-008-2
func PasswordDigest(nonce []byte, created, password string) string {
	h := sha1.New()
	h.Write(nonce)
	h.Write([]byte(created))
	h.Write([]byte(password))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

const envelopeHead = `<?xml version="1.0" encoding="UTF-8"?>` +
	`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"` +
	` xmlns:tds="http://www.onvif.org/ver10/device/wsdl"` +
	` xmlns:trt="http://www.onvif.org/ver10/media/wsdl"` +
	` xmlns:tt="http://www.onvif.org/ver10/schema">`

func (c *Client) security() string {
	if c.Username == "" {
		return ""
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	created := now().Add(c.ClockOffset).UTC().Format("2006-01-02T15:04:05Z")
	var b strings.Builder
	b.WriteString(`<s:Header><wsse:Security s:mustUnderstand="1"` +
		` xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"` +
		` xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">` +
		`<wsse:UsernameToken><wsse:Username>`)
	_ = xml.EscapeText(&b, []byte(c.Username))
	b.WriteString(`</wsse:Username><wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">`)
	b.WriteString(PasswordDigest(nonce, created, c.Password))
	b.WriteString(`</wsse:Password><wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">`)
	b.WriteString(base64.StdEncoding.EncodeToString(nonce))
	b.WriteString(`</wsse:Nonce><wsu:Created>` + created + `</wsu:Created></wsse:UsernameToken></wsse:Security></s:Header>`)
	return b.String()
}

// call posts body (the inner Body XML) to url and decodes the response element into T.
func call[T any](ctx context.Context, c *Client, url, body string) (T, error) {
	var zero T
	env := envelopeHead + c.security() + `<s:Body>` + body + `</s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(env))
	if err != nil {
		return zero, err
	}
	req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return zero, err
	}
	var out struct {
		Body struct {
			Fault *Fault `xml:"Fault"`
			Resp  T      `xml:",any"`
		} `xml:"Body"`
	}
	perr := xml.Unmarshal(data, &out)
	if perr == nil && out.Body.Fault != nil {
		out.Body.Fault.HTTP = resp.StatusCode
		return zero, out.Body.Fault
	}
	if resp.StatusCode/100 != 2 {
		return zero, &Fault{HTTP: resp.StatusCode, Reason: "HTTP " + resp.Status}
	}
	if perr != nil {
		return zero, fmt.Errorf("onvif: bad response: %w", perr)
	}
	return out.Body.Resp, nil
}

// ErrNotONVIF means the address answered but not as an ONVIF device.
var ErrNotONVIF = errors.New("not an ONVIF device service")
