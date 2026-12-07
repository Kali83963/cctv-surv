# SPEC-008: ONVIF discovery, probe and camera credentials

| Field | Value |
|---|---|
| Status | Approved |
| Milestone | M1.2 |
| Revisions | 2026-12-07 r1: initial |

## 1. Context
Plan §6.2.1 (camera onboarding). The cameras are direct IP cameras (ONVIF/RTSP), with no VMS. Onboarding must find cameras, read their capabilities and stream URIs, and store credentials safely.

## 2. Requirements
- **REQ-008-1**: WS-Discovery. Send a multicast `Probe` for `dn:NetworkVideoTransmitter` to 239.255.255.250:3702 and collect `ProbeMatch` XAddrs until a timeout. Results are deduplicated by endpoint reference. Discovery needs layer-2 access to the camera VLAN (host networking on the edge node). On Docker Desktop it finds nothing, and manual probe by address is the fallback.
- **REQ-008-2**: SOAP client (`internal/onvif`) with WS-Security UsernameToken **PasswordDigest** (`Base64(SHA1(nonce ‖ created ‖ password))`). The device clock offset is applied to `Created` so that cameras with wrong clocks still authenticate.
- **REQ-008-3**: Probe a device: `GetSystemDateAndTime` (clock offset), `GetDeviceInformation`, `GetCapabilities` (media service address), `GetProfiles` (encoding, resolution, fps, bitrate), and `GetStreamUri` (RTP-Unicast / RTSP) plus `GetSnapshotUri` per profile. It recommends a **main** profile (highest resolution) and an **analytics** profile (lowest resolution ≥ 640 px wide; otherwise the main profile).
- **REQ-008-4**: `POST /v1/onvif/probe {address, username, password}` returns the device info and profiles. `POST /v1/onvif/discover {timeout_ms}` returns discovered addresses. The probe never echoes the password, and SOAP faults map to 4xx with the fault reason.
- **REQ-008-5**: Credentials are never stored in plaintext, never returned by the API, and never logged. `camera_secrets(camera_id, ciphertext, nonce)` uses AES-256-GCM with a key from `CV_SECRET_KEY` (32 bytes, base64). If no key is configured, a request that includes credentials is rejected with 400. `POST /v1/cameras` accepts optional `username`/`password`. Relay sync (SPEC-009) decrypts them to build the source URL. `stream_url` must not contain user info.
- **REQ-008-6**: Stream URIs returned by cameras often contain the camera's internal IP and ignore NAT. The probe reports them as-is. It is the caller's job to choose, and register exactly what the relay can reach.

## 3. Design
Media service version 1 (`ver10/media`) for M1. Media2 (`ver20`, H.265 profiles) comes later. XML is parsed by local element names (namespace-agnostic), because vendors prefix inconsistently.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-008-1 | `onvif/discovery_test.go: TestParseProbeMatches` (Hikvision- and Axis-style fixtures, dedupe) |
| REQ-008-2 | `onvif/soap_test.go: TestPasswordDigest` (known vector), `TestClockOffsetApplied` |
| REQ-008-3 | `onvif/device_test.go: TestProbeAgainstFakeDevice` (httptest ONVIF device, 2 profiles) |
| REQ-008-4 | `TestProbeAgainstFakeDevice` (fault → error); manual: curl probe |
| REQ-008-5 | `secrets/secrets_test.go: TestSealOpen`, `TestNoKeyRejects`; `mapsvc_test.go: TestStreamURLWithUserInfoRejected` |

## 5. Out of scope
PTZ, events/analytics services, Media2, certificate-based auth, Vault integration (M2).

## 6. Implementation notes
