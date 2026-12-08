# SPEC-008: ONVIF discovery, probe and camera credentials

| Field | Value |
|---|---|
| Status | Implemented: verified 2026-12-07 (no physical camera yet) |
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
- **Packages:**
  - `internal/onvif`: `soap.go` (envelope, PasswordDigest, faults), `device.go` (Probe, DeviceURL, Recommend, StripUserInfo), `discovery.go` (Probe message, ParseProbeMatches, Merge, Discover).
  - `internal/secrets`: AES-256-GCM `Box`, with the camera ID as additional authenticated data.
  - Migration `0004_camera_secrets`.
  - Generic `call[T]` decodes `Body/<any>` by local name. The tests use the vendor prefixes `SOAP-ENV`, `env` and `d`.
- **Additions beyond the spec:**
  - **Media XAddr host rewrite.** Cameras behind NAT advertise their internal IP in `GetCapabilities`. If the media XAddr host differs from the host the caller used, the probe keeps the XAddr path but uses the caller's host and scheme. Stream URIs are still reported exactly as returned (REQ-008-6), except that embedded user info is removed (REQ-008-5).
  - **Recommendation rules.** Profiles without a stream URI are skipped, and H.264/H.265 profiles are preferred over JPEG/MPEG4.
  - **`clear_credentials: true`** on `POST /v1/cameras` deletes stored credentials. An empty `username` keeps the existing ones.
  - **`has_credentials`** in camera responses.
  - `stream_url` must be `rtsp://` or `rtsps://` with a host.
- **API status codes:**
  - Probe: 401 for `NotAuthorized` faults or HTTP 401; 422 for other faults (including a non-ONVIF HTTP server); 502 when unreachable; 400 for a bad address.
  - Discover: timeout defaults to 3 s, capped at 15 s.
- **Dev key.** compose sets `CV_SECRET_KEY` to a public dev-only default (`${CV_SECRET_KEY:-…}`). Real deployments must override it. Without a key the gateway logs a warning and refuses credentials with 400.
- **MediaMTX redacts credentials** when listing paths. Without handling, relay sync re-patched credentialed paths every 30 s. Fixed by remembering the applied source (`relay_test.go: TestSyncWithRedactedCredentials`). After a gateway restart, each credentialed path is re-applied once.
- **Known gaps (follow-ups):**
  1. **Wrong camera password.** The worker's health shows the relay's `404 Not Found`. The real cause (`401` from the camera) is only in the MediaMTX log. Surfacing relay source errors in camera health is an M2 task (MediaMTX `/v3/paths/get`).
  2. **The probe endpoint can reach any host the gateway can reach (SSRF).** The API is unauthenticated in dev. Before deployment it needs authentication (M2, Keycloak) and an allow-list of camera subnets.
  3. **No physical camera has been probed yet.** The protocol is verified against a fake device built from the ONVIF schemas. Checking real vendors (Hikvision, Dahua, Axis) is part of SPEC-011.
- **Verified** (Docker, full stack):
  - Credentials in `stream_url` → 400, and the password is not echoed.
  - `cam-securecam` registered with username/password → 200 with `has_credentials: true` and no password in the response. The DB holds 45 B of ciphertext and a 12 B nonce, with no plaintext.
  - The relay pulled the credential-protected path (anonymous read → 401), and the camera came online at 10 fps, 640×360.
  - With a wrong password the camera went offline. After correcting the password it came back online.
  - Probe status codes behaved as listed above, and discover returned an empty list with a note.
  - `grep` for the passwords across all service logs found 0 hits.
