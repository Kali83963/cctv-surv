package onvif

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// REQ-008-2: independent vector (Python hashlib: b64(sha1(bytes(range(16)) + created + password))).
func TestPasswordDigest(t *testing.T) {
	nonce := make([]byte, 16)
	for i := range nonce {
		nonce[i] = byte(i)
	}
	if got := PasswordDigest(nonce, "2026-12-07T12:00:00Z", "admin123"); got != "M+rTztQls/FisSTV+px9EPPISns=" {
		t.Fatalf("digest %s", got)
	}
}

// fakeDevice is an ONVIF device whose clock runs `skew` ahead of real time and which
// verifies the WS-Security digest against `password`.
type fakeDevice struct {
	srv      *httptest.Server
	user     string
	password string
	skew     time.Duration
	calls    []string
}

type secHeader struct {
	Header struct {
		Username string `xml:"Security>UsernameToken>Username"`
		Password string `xml:"Security>UsernameToken>Password"`
		Nonce    string `xml:"Security>UsernameToken>Nonce"`
		Created  string `xml:"Security>UsernameToken>Created"`
	} `xml:"Header"`
	Body struct {
		Inner struct {
			XMLName xml.Name
			Token   string `xml:"ProfileToken"`
		} `xml:",any"`
	} `xml:"Body"`
}

const respHead = `<?xml version="1.0"?><SOAP-ENV:Envelope xmlns:SOAP-ENV="http://www.w3.org/2003/05/soap-envelope" ` +
	`xmlns:tds="http://www.onvif.org/ver10/device/wsdl" xmlns:trt="http://www.onvif.org/ver10/media/wsdl" ` +
	`xmlns:tt="http://www.onvif.org/ver10/schema" xmlns:ter="http://www.onvif.org/ver10/error"><SOAP-ENV:Body>`
const respTail = `</SOAP-ENV:Body></SOAP-ENV:Envelope>`

func (f *fakeDevice) authorized(h secHeader) bool {
	if h.Header.Username != f.user {
		return false
	}
	created, err := time.Parse(time.RFC3339, h.Header.Created)
	if err != nil {
		return false
	}
	devNow := time.Now().Add(f.skew)
	if d := created.Sub(devNow); d > 5*time.Second || d < -5*time.Second {
		return false // stale or future Created: what real cameras do with a wrong clock offset
	}
	nonce, err := base64.StdEncoding.DecodeString(h.Header.Nonce)
	return err == nil && PasswordDigest(nonce, h.Header.Created, f.password) == h.Header.Password
}

func (f *fakeDevice) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	var h secHeader
	if err := xml.Unmarshal(data, &h); err != nil {
		http.Error(w, "bad xml", 400)
		return
	}
	op := h.Body.Inner.XMLName.Local
	f.calls = append(f.calls, op)
	w.Header().Set("Content-Type", "application/soap+xml")
	if op != "GetSystemDateAndTime" && !f.authorized(h) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, respHead+`<SOAP-ENV:Fault><SOAP-ENV:Code><SOAP-ENV:Value>SOAP-ENV:Sender</SOAP-ENV:Value>`+
			`<SOAP-ENV:Subcode><SOAP-ENV:Value>ter:NotAuthorized</SOAP-ENV:Value></SOAP-ENV:Subcode></SOAP-ENV:Code>`+
			`<SOAP-ENV:Reason><SOAP-ENV:Text xml:lang="en">Sender not Authorized</SOAP-ENV:Text></SOAP-ENV:Reason></SOAP-ENV:Fault>`+respTail)
		return
	}
	var body string
	switch op {
	case "GetSystemDateAndTime":
		t := time.Now().Add(f.skew).UTC()
		body = fmt.Sprintf(`<tds:GetSystemDateAndTimeResponse><tds:SystemDateAndTime><tt:DateTimeType>NTP</tt:DateTimeType>`+
			`<tt:UTCDateTime><tt:Time><tt:Hour>%d</tt:Hour><tt:Minute>%d</tt:Minute><tt:Second>%d</tt:Second></tt:Time>`+
			`<tt:Date><tt:Year>%d</tt:Year><tt:Month>%d</tt:Month><tt:Day>%d</tt:Day></tt:Date></tt:UTCDateTime>`+
			`</tds:SystemDateAndTime></tds:GetSystemDateAndTimeResponse>`, t.Hour(), t.Minute(), t.Second(), t.Year(), int(t.Month()), t.Day())
	case "GetDeviceInformation":
		body = `<tds:GetDeviceInformationResponse><tds:Manufacturer>ACME</tds:Manufacturer><tds:Model>DS-2CD2143</tds:Model>` +
			`<tds:FirmwareVersion>V5.7.3</tds:FirmwareVersion><tds:SerialNumber>SN123</tds:SerialNumber><tds:HardwareId>88</tds:HardwareId>` +
			`</tds:GetDeviceInformationResponse>`
	case "GetCapabilities":
		// Advertises its internal address, as cameras behind NAT do.
		body = `<tds:GetCapabilitiesResponse><tds:Capabilities><tt:Media><tt:XAddr>http://192.168.1.64/onvif/Media</tt:XAddr>` +
			`</tt:Media></tds:Capabilities></tds:GetCapabilitiesResponse>`
	case "GetProfiles":
		body = `<trt:GetProfilesResponse>` +
			`<trt:Profiles token="Profile_1" fixed="true"><tt:Name>mainStream</tt:Name><tt:VideoEncoderConfiguration token="V1">` +
			`<tt:Encoding>H264</tt:Encoding><tt:Resolution><tt:Width>2560</tt:Width><tt:Height>1440</tt:Height></tt:Resolution>` +
			`<tt:RateControl><tt:FrameRateLimit>25</tt:FrameRateLimit><tt:BitrateLimit>6144</tt:BitrateLimit></tt:RateControl>` +
			`</tt:VideoEncoderConfiguration></trt:Profiles>` +
			`<trt:Profiles token="Profile_2" fixed="true"><tt:Name>subStream</tt:Name><tt:VideoEncoderConfiguration token="V2">` +
			`<tt:Encoding>H264</tt:Encoding><tt:Resolution><tt:Width>640</tt:Width><tt:Height>360</tt:Height></tt:Resolution>` +
			`<tt:RateControl><tt:FrameRateLimit>15</tt:FrameRateLimit><tt:BitrateLimit>512</tt:BitrateLimit></tt:RateControl>` +
			`</tt:VideoEncoderConfiguration></trt:Profiles>` +
			`<trt:Profiles token="Profile_3"><tt:Name>jpeg</tt:Name><tt:VideoEncoderConfiguration token="V3">` +
			`<tt:Encoding>JPEG</tt:Encoding><tt:Resolution><tt:Width>352</tt:Width><tt:Height>288</tt:Height></tt:Resolution>` +
			`</tt:VideoEncoderConfiguration></trt:Profiles></trt:GetProfilesResponse>`
	case "GetStreamUri":
		n := strings.TrimPrefix(h.Body.Inner.Token, "Profile_")
		body = `<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>rtsp://admin:` + f.password + `@192.168.1.64:554/Streaming/Channels/10` + n +
			`</tt:Uri></trt:MediaUri></trt:GetStreamUriResponse>`
	case "GetSnapshotUri":
		w.WriteHeader(http.StatusInternalServerError)
		body = `<SOAP-ENV:Fault><SOAP-ENV:Code><SOAP-ENV:Value>SOAP-ENV:Receiver</SOAP-ENV:Value></SOAP-ENV:Code>` +
			`<SOAP-ENV:Reason><SOAP-ENV:Text>not supported</SOAP-ENV:Text></SOAP-ENV:Reason></SOAP-ENV:Fault>`
	default:
		http.Error(w, "unknown op "+op, 400)
		return
	}
	fmt.Fprint(w, respHead+body+respTail)
}

func newFake(t *testing.T, skew time.Duration) *fakeDevice {
	f := &fakeDevice{user: "admin", password: "Cam-Pass1", skew: skew}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

// REQ-008-3, REQ-008-4, REQ-008-5, REQ-008-6: full probe against a device whose clock is 2 h off.
func TestProbeAgainstFakeDevice(t *testing.T) {
	f := newFake(t, 2*time.Hour)
	addr := strings.TrimPrefix(f.srv.URL, "http://")
	info, err := NewClient("admin", "Cam-Pass1").Probe(context.Background(), addr)
	if err != nil {
		t.Fatalf("probe: %v (calls %v)", err, f.calls)
	}
	if info.Manufacturer != "ACME" || info.Model != "DS-2CD2143" || info.Serial != "SN123" {
		t.Fatalf("device info %+v", info)
	}
	if d := info.ClockOffsetS - 7200; d > 2 || d < -2 {
		t.Fatalf("clock offset %.0f s, want 7200", info.ClockOffsetS)
	}
	if !strings.HasPrefix(info.MediaAddress, f.srv.URL) {
		t.Fatalf("media address %s not rewritten to the reachable host", info.MediaAddress)
	}
	if len(info.Profiles) != 3 || info.MainProfile != "Profile_1" || info.AnalyticsProfile != "Profile_2" {
		t.Fatalf("profiles %+v main=%s analytics=%s", info.Profiles, info.MainProfile, info.AnalyticsProfile)
	}
	p := info.Profiles[1]
	if p.Width != 640 || p.FPS != 15 || p.BitrateKbps != 512 || p.Encoding != "h264" {
		t.Fatalf("profile 2 %+v", p)
	}
	// REQ-008-6: the URI keeps the camera's own address; REQ-008-5: embedded credentials are removed.
	if p.StreamURI != "rtsp://192.168.1.64:554/Streaming/Channels/102" {
		t.Fatalf("stream uri %q", p.StreamURI)
	}
	for _, pr := range info.Profiles {
		if strings.Contains(pr.StreamURI, "Cam-Pass1") {
			t.Fatal("password echoed in stream URI")
		}
	}
	if p.SnapshotURI != "" {
		t.Fatal("snapshot fault should leave SnapshotURI empty")
	}
}

// REQ-008-2: without the device clock offset, the same credentials are rejected by the skewed device;
// REQ-008-4: the fault surfaces with its reason and is recognisable as an auth failure.
func TestClockOffsetApplied(t *testing.T) {
	f := newFake(t, 2*time.Hour)
	c := NewClient("admin", "Cam-Pass1")
	_, err := call[deviceInformationResp](context.Background(), c, f.srv.URL+"/onvif/device_service", `<tds:GetDeviceInformation/>`)
	var fault *Fault
	if !errors.As(err, &fault) || !fault.Unauthorized() || !strings.Contains(fault.Error(), "Sender not Authorized") {
		t.Fatalf("want NotAuthorized fault without offset, got %v", err)
	}
	c.ClockOffset = 2 * time.Hour
	if _, err := call[deviceInformationResp](context.Background(), c, f.srv.URL+"/onvif/device_service", `<tds:GetDeviceInformation/>`); err != nil {
		t.Fatalf("with offset: %v", err)
	}
}

// REQ-008-4: wrong password → NotAuthorized fault, and the password is not in the error.
func TestProbeWrongPassword(t *testing.T) {
	f := newFake(t, 0)
	_, err := NewClient("admin", "wrong-pw").Probe(context.Background(), f.srv.URL)
	var fault *Fault
	if !errors.As(err, &fault) || !fault.Unauthorized() || strings.Contains(err.Error(), "wrong-pw") {
		t.Fatalf("got %v", err)
	}
}

func TestDeviceURL(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.64":                      "http://192.168.1.64/onvif/device_service",
		"192.168.1.64:8000":                 "http://192.168.1.64:8000/onvif/device_service",
		"http://u:p@cam.local/onvif/device": "http://cam.local/onvif/device",
		"https://cam.local":                 "https://cam.local/onvif/device_service",
	} {
		if got, err := DeviceURL(in); err != nil || got != want {
			t.Errorf("%s: got %s %v, want %s", in, got, err, want)
		}
	}
	if _, err := DeviceURL("rtsp://cam"); err == nil {
		t.Error("rtsp scheme accepted as device URL")
	}
}

const hikMatch = `<?xml version="1.0" encoding="UTF-8"?><env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope" ` +
	`xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:wsdd="http://schemas.xmlsoap.org/ws/2005/04/discovery">` +
	`<env:Header><wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/ProbeMatches</wsa:Action></env:Header><env:Body>` +
	`<wsdd:ProbeMatches><wsdd:ProbeMatch><wsa:EndpointReference><wsa:Address>urn:uuid:a1b2c3d4-0000-1111-2222-bcbac0ffee01</wsa:Address>` +
	`</wsa:EndpointReference><wsdd:Types>dn:NetworkVideoTransmitter tds:Device</wsdd:Types>` +
	`<wsdd:Scopes>onvif://www.onvif.org/type/video_encoder onvif://www.onvif.org/name/HIKVISION%20DS-2CD2143G2 onvif://www.onvif.org/hardware/DS-2CD2143G2-I onvif://www.onvif.org/location/city/hangzhou</wsdd:Scopes>` +
	`<wsdd:XAddrs>http://192.168.1.64/onvif/device_service</wsdd:XAddrs><wsdd:MetadataVersion>10</wsdd:MetadataVersion>` +
	`</wsdd:ProbeMatch></wsdd:ProbeMatches></env:Body></env:Envelope>`

const axisMatch = `<?xml version="1.0" encoding="UTF-8"?><SOAP-ENV:Envelope xmlns:SOAP-ENV="http://www.w3.org/2003/05/soap-envelope" ` +
	`xmlns:wsa5="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery">` +
	`<SOAP-ENV:Body><d:ProbeMatches><d:ProbeMatch><wsa5:EndpointReference><wsa5:Address>urn:uuid:aaaaaaaa-bbbb-cccc-dddd-00408c000001</wsa5:Address>` +
	`</wsa5:EndpointReference><d:Scopes>onvif://www.onvif.org/name/AXIS onvif://www.onvif.org/hardware/P3245-LV</d:Scopes>` +
	`<d:XAddrs>http://10.0.5.20/onvif/device_service http://[fe80::240:8cff:fe00:1]/onvif/device_service</d:XAddrs>` +
	`</d:ProbeMatch></d:ProbeMatches></SOAP-ENV:Body></SOAP-ENV:Envelope>`

// REQ-008-1: vendor-style answers parse; repeated answers deduplicate by endpoint reference.
func TestParseProbeMatches(t *testing.T) {
	seen := map[string]*Discovered{}
	for _, pkt := range []string{hikMatch, axisMatch, hikMatch} {
		ds, err := ParseProbeMatches([]byte(pkt))
		if err != nil {
			t.Fatal(err)
		}
		Merge(seen, ds)
	}
	if len(seen) != 2 {
		t.Fatalf("want 2 devices, got %d", len(seen))
	}
	hik := seen["urn:uuid:a1b2c3d4-0000-1111-2222-bcbac0ffee01"]
	if hik == nil || hik.Name != "HIKVISION DS-2CD2143G2" || hik.Hardware != "DS-2CD2143G2-I" ||
		len(hik.XAddrs) != 1 || hik.XAddrs[0] != "http://192.168.1.64/onvif/device_service" {
		t.Fatalf("hik %+v", hik)
	}
	axis := seen["urn:uuid:aaaaaaaa-bbbb-cccc-dddd-00408c000001"]
	if axis == nil || len(axis.XAddrs) != 2 || axis.Hardware != "P3245-LV" {
		t.Fatalf("axis %+v", axis)
	}
	if !strings.Contains(string(probeMessage()), "dn:NetworkVideoTransmitter") {
		t.Fatal("probe does not ask for NetworkVideoTransmitter")
	}
}

func TestRecommendFallsBackToMain(t *testing.T) {
	main, an := Recommend([]Profile{
		{Token: "a", Encoding: "h264", Width: 1920, Height: 1080, StreamURI: "rtsp://x/a"},
		{Token: "b", Encoding: "h264", Width: 352, Height: 288, StreamURI: "rtsp://x/b"},
	})
	if main != "a" || an != "a" {
		t.Fatalf("main=%s analytics=%s, want a/a (sub-stream below 640 px)", main, an)
	}
}
