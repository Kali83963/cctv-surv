package onvif

import (
	"context"
	"encoding/xml"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Profile is one media profile of a device. REQ-008-3
type Profile struct {
	Token       string  `json:"token"`
	Name        string  `json:"name"`
	Encoding    string  `json:"encoding"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	FPS         float64 `json:"fps"`
	BitrateKbps int     `json:"bitrate_kbps"`
	StreamURI   string  `json:"stream_uri"`
	SnapshotURI string  `json:"snapshot_uri,omitempty"`
	Error       string  `json:"error,omitempty"` // GetStreamUri failed for this profile
}

// DeviceInfo is the result of probing a device. It never contains credentials.
type DeviceInfo struct {
	Address          string    `json:"address"` // device service URL
	Manufacturer     string    `json:"manufacturer"`
	Model            string    `json:"model"`
	Firmware         string    `json:"firmware"`
	Serial           string    `json:"serial"`
	HardwareID       string    `json:"hardware_id"`
	ClockOffsetS     float64   `json:"clock_offset_s"`
	MediaAddress     string    `json:"media_address"`
	Profiles         []Profile `json:"profiles"`
	MainProfile      string    `json:"main_profile"`      // token: highest resolution
	AnalyticsProfile string    `json:"analytics_profile"` // token: lowest resolution ≥ 640 px wide
	// Stream URIs are reported as the camera returns them; they may name an internal IP. REQ-008-6
}

// DeviceURL turns "host", "host:port" or a full URL into the device service URL.
func DeviceURL(address string) (string, error) {
	a := strings.TrimSpace(address)
	if a == "" {
		return "", fmt.Errorf("address is required")
	}
	if !strings.Contains(a, "://") {
		a = "http://" + a
	}
	u, err := url.Parse(a)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("address must be host[:port] or an http(s) URL")
	}
	u.User = nil
	if u.Path == "" || u.Path == "/" {
		u.Path = "/onvif/device_service"
	}
	return u.String(), nil
}

// StripUserInfo removes credentials embedded in a URI (some cameras echo them). REQ-008-5
func StripUserInfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}

type xmlDateTime struct {
	Date struct {
		Year  int `xml:"Year"`
		Month int `xml:"Month"`
		Day   int `xml:"Day"`
	} `xml:"Date"`
	Time struct {
		Hour   int `xml:"Hour"`
		Minute int `xml:"Minute"`
		Second int `xml:"Second"`
	} `xml:"Time"`
}

func (d xmlDateTime) time() (time.Time, bool) {
	if d.Date.Year == 0 {
		return time.Time{}, false
	}
	return time.Date(d.Date.Year, time.Month(d.Date.Month), d.Date.Day, d.Time.Hour, d.Time.Minute, d.Time.Second, 0, time.UTC), true
}

type systemDateAndTimeResp struct {
	UTC xmlDateTime `xml:"SystemDateAndTime>UTCDateTime"`
}

type deviceInformationResp struct {
	Manufacturer    string `xml:"Manufacturer"`
	Model           string `xml:"Model"`
	FirmwareVersion string `xml:"FirmwareVersion"`
	SerialNumber    string `xml:"SerialNumber"`
	HardwareID      string `xml:"HardwareId"`
}

type capabilitiesResp struct {
	MediaXAddr string `xml:"Capabilities>Media>XAddr"`
}

type profilesResp struct {
	Profiles []struct {
		Token string `xml:"token,attr"`
		Name  string `xml:"Name"`
		VEC   struct {
			Encoding string  `xml:"Encoding"`
			Width    int     `xml:"Resolution>Width"`
			Height   int     `xml:"Resolution>Height"`
			FPS      float64 `xml:"RateControl>FrameRateLimit"`
			Bitrate  int     `xml:"RateControl>BitrateLimit"`
		} `xml:"VideoEncoderConfiguration"`
	} `xml:"Profiles"`
}

type mediaURIResp struct {
	URI string `xml:"MediaUri>Uri"`
}

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Probe reads device information, media profiles and stream URIs. REQ-008-3
func (c *Client) Probe(ctx context.Context, address string) (*DeviceInfo, error) {
	devURL, err := DeviceURL(address)
	if err != nil {
		return nil, err
	}
	info := &DeviceInfo{Address: devURL}

	// Clock first, unauthenticated: the offset makes the digest valid on cameras with wrong clocks.
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	anon := &Client{HTTP: c.HTTP}
	if dt, err := call[systemDateAndTimeResp](ctx, anon, devURL, `<tds:GetSystemDateAndTime/>`); err == nil {
		if t, ok := dt.UTC.time(); ok {
			c.ClockOffset = t.Sub(now()).Round(time.Second)
			info.ClockOffsetS = c.ClockOffset.Seconds()
		}
	} else if _, isFault := err.(*Fault); !isFault {
		return nil, err // unreachable or not SOAP at all
	}

	di, err := call[deviceInformationResp](ctx, c, devURL, `<tds:GetDeviceInformation/>`)
	if err != nil {
		return nil, err
	}
	info.Manufacturer, info.Model, info.Firmware = di.Manufacturer, di.Model, di.FirmwareVersion
	info.Serial, info.HardwareID = di.SerialNumber, di.HardwareID

	caps, err := call[capabilitiesResp](ctx, c, devURL, `<tds:GetCapabilities><tds:Category>All</tds:Category></tds:GetCapabilities>`)
	if err != nil {
		return nil, err
	}
	media := strings.TrimSpace(caps.MediaXAddr)
	if media == "" {
		return nil, fmt.Errorf("%w: no media service in capabilities", ErrNotONVIF)
	}
	info.MediaAddress = sameHost(devURL, media)

	pr, err := call[profilesResp](ctx, c, info.MediaAddress, `<trt:GetProfiles/>`)
	if err != nil {
		return nil, err
	}
	for _, p := range pr.Profiles {
		prof := Profile{Token: p.Token, Name: p.Name, Encoding: strings.ToLower(p.VEC.Encoding),
			Width: p.VEC.Width, Height: p.VEC.Height, FPS: p.VEC.FPS, BitrateKbps: p.VEC.Bitrate}
		tok := escape(p.Token)
		su, err := call[mediaURIResp](ctx, c, info.MediaAddress, `<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream>`+
			`<tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trt:StreamSetup><trt:ProfileToken>`+tok+`</trt:ProfileToken></trt:GetStreamUri>`)
		if err != nil {
			prof.Error = err.Error()
		} else {
			prof.StreamURI = StripUserInfo(strings.TrimSpace(su.URI))
		}
		if sn, err := call[mediaURIResp](ctx, c, info.MediaAddress, `<trt:GetSnapshotUri><trt:ProfileToken>`+tok+`</trt:ProfileToken></trt:GetSnapshotUri>`); err == nil {
			prof.SnapshotURI = StripUserInfo(strings.TrimSpace(sn.URI))
		}
		info.Profiles = append(info.Profiles, prof)
	}
	info.MainProfile, info.AnalyticsProfile = Recommend(info.Profiles)
	return info, nil
}

// sameHost keeps the media XAddr's path but, when the device advertised a different host
// (typically its internal IP behind NAT), uses the host the caller reached it on.
func sameHost(deviceURL, xaddr string) string {
	d, err1 := url.Parse(deviceURL)
	x, err2 := url.Parse(xaddr)
	if err1 != nil || err2 != nil || x.Host == "" {
		return xaddr
	}
	if dh, _, _ := net.SplitHostPort(hostPort(d)); dh != "" {
		if xh, _, _ := net.SplitHostPort(hostPort(x)); xh != dh {
			x.Host = d.Host
			x.Scheme = d.Scheme
		}
	}
	return x.String()
}

func hostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	return net.JoinHostPort(u.Hostname(), "80")
}

// Recommend picks the main profile (highest resolution) and the analytics profile (lowest
// resolution at least 640 px wide, otherwise main). Video codecs H.264/H.265 are preferred
// over JPEG/MPEG4 when present; profiles without a stream URI are skipped. REQ-008-3
func Recommend(ps []Profile) (main, analytics string) {
	var cands []Profile
	for _, p := range ps {
		if p.StreamURI != "" && (p.Encoding == "h264" || p.Encoding == "h265") {
			cands = append(cands, p)
		}
	}
	if len(cands) == 0 {
		for _, p := range ps {
			if p.StreamURI != "" {
				cands = append(cands, p)
			}
		}
	}
	if len(cands) == 0 {
		return "", ""
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].Width*cands[i].Height > cands[j].Width*cands[j].Height })
	main, analytics = cands[0].Token, cands[0].Token
	for i := len(cands) - 1; i >= 0; i-- {
		if cands[i].Width >= 640 {
			analytics = cands[i].Token
			break
		}
	}
	return main, analytics
}
