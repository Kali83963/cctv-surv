package onvif

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Discovered is a device that answered a WS-Discovery probe. REQ-008-1
type Discovered struct {
	EndpointRef string   `json:"endpoint_ref"`
	XAddrs      []string `json:"xaddrs"`
	Name        string   `json:"name,omitempty"`     // from onvif://www.onvif.org/name/ scope
	Hardware    string   `json:"hardware,omitempty"` // from onvif://www.onvif.org/hardware/ scope
	Scopes      []string `json:"scopes,omitempty"`
}

// MulticastAddr is the WS-Discovery group.
const MulticastAddr = "239.255.255.250:3702"

func probeMessage() []byte {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	h := hex.EncodeToString(id)
	uuid := h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>` +
		`<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope" xmlns:w="http://schemas.xmlsoap.org/ws/2004/08/addressing"` +
		` xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" xmlns:dn="http://www.onvif.org/ver10/network/wsdl">` +
		`<e:Header><w:MessageID>uuid:` + uuid + `</w:MessageID>` +
		`<w:To e:mustUnderstand="true">urn:schemas-xmlsoap-org:ws:2005:04:discovery</w:To>` +
		`<w:Action e:mustUnderstand="true">http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</w:Action></e:Header>` +
		`<e:Body><d:Probe><d:Types>dn:NetworkVideoTransmitter</d:Types></d:Probe></e:Body></e:Envelope>`)
}

type probeMatches struct {
	Body struct {
		Matches []struct {
			Address string `xml:"EndpointReference>Address"`
			Scopes  string `xml:"Scopes"`
			XAddrs  string `xml:"XAddrs"`
		} `xml:"ProbeMatches>ProbeMatch"`
	} `xml:"Body"`
}

// ParseProbeMatches parses one ProbeMatches packet.
func ParseProbeMatches(data []byte) ([]Discovered, error) {
	var pm probeMatches
	if err := xml.Unmarshal(data, &pm); err != nil {
		return nil, err
	}
	var out []Discovered
	for _, m := range pm.Body.Matches {
		d := Discovered{EndpointRef: strings.TrimSpace(m.Address), XAddrs: strings.Fields(m.XAddrs), Scopes: strings.Fields(m.Scopes)}
		for _, s := range d.Scopes {
			if v, ok := strings.CutPrefix(s, "onvif://www.onvif.org/name/"); ok {
				d.Name = unescape(v)
			}
			if v, ok := strings.CutPrefix(s, "onvif://www.onvif.org/hardware/"); ok {
				d.Hardware = unescape(v)
			}
		}
		if d.EndpointRef == "" && len(d.XAddrs) > 0 {
			d.EndpointRef = d.XAddrs[0]
		}
		if d.EndpointRef != "" {
			out = append(out, d)
		}
	}
	return out, nil
}

func unescape(s string) string {
	if v, err := url.PathUnescape(s); err == nil {
		return v
	}
	return s
}

// Merge adds devices to seen, deduplicating by endpoint reference (XAddrs are unioned).
func Merge(seen map[string]*Discovered, ds []Discovered) {
	for _, d := range ds {
		cur, ok := seen[d.EndpointRef]
		if !ok {
			cp := d
			seen[d.EndpointRef] = &cp
			continue
		}
		for _, x := range d.XAddrs {
			if !contains(cur.XAddrs, x) {
				cur.XAddrs = append(cur.XAddrs, x)
			}
		}
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Discover multicasts a Probe and collects answers until timeout. It needs layer-2 access
// to the camera network; inside Docker Desktop it finds nothing. REQ-008-1
func Discover(ctx context.Context, timeout time.Duration) ([]Discovered, error) {
	group, err := net.ResolveUDPAddr("udp4", MulticastAddr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	msg := probeMessage()
	// Send twice: UDP multicast is lossy and devices answer each probe at most once.
	for i := 0; i < 2; i++ {
		if _, err := conn.WriteToUDP(msg, group); err != nil {
			return nil, err
		}
	}
	seen := map[string]*Discovered{}
	buf := make([]byte, 64<<10)
	for ctx.Err() == nil {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			break // deadline reached
		}
		if ds, err := ParseProbeMatches(buf[:n]); err == nil {
			Merge(seen, ds)
		}
	}
	out := make([]Discovered, 0, len(seen))
	for _, d := range seen {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EndpointRef < out[j].EndpointRef })
	return out, nil
}
