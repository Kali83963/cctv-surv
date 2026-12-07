# SPEC-006: Prototype web UI

| Field | Value |
|---|---|
| Status | Implemented — verified 2026-12-07 (see CHANGELOG) |
| Milestone | M0.6 |
| Revisions | 2026-12-07 r1: initial |

## 1. Context
Plan §12. ADR-005: vanilla JS and canvas, served by the api-gateway at `/`.

## 2. Requirements
- **REQ-006-1**: Floor selector. The floor canvas is drawn to scale with bounds, walls, zones (name, live count/capacity), and cameras (icon, heading, FOV polygon).
- **REQ-006-2**: Layer toggles: FOV, blind spots (hatched), heatmap, zones.
- **REQ-006-3**: Coverage panel: overall coverage %, overlap, and coverage % per zone (from `/coverage`).
- **REQ-006-4**: **Live** mode subscribes to SSE and redraws the occupancy heatmap at 1 Hz. It shows the total occupancy and per-zone bars against capacity, with a status colour (green < 70%, amber 70–90%, red > 90%).
- **REQ-006-5**: **Historical** mode: a time range (presets 15 min / 1 h / 24 h / custom) and a metric (occupancy, dwell). It draws the heatmap from `/heatmap` and a total-occupancy line chart from `/timeseries`. A job selector shows replayed recorded-footage jobs.
- **REQ-006-6**: The heatmap uses a single-hue sequential scale with a legend showing units. Values are shown on hover (cell value, zone).

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-006-1…6 | manual check in a browser with the demo seed and the live worker running |

## 5. Out of scope
Calibration studio (M1), authentication, React/MapLibre (M2).

## 6. Implementation notes
- Light theme only. Dark mode is deferred because this UI is throwaway (ADR-005).
- The live heatmap scale is fixed at 0–1 person per cell (30 s EMA computed in the browser). The history scale is the 98th percentile of the range, and the legend shows `≥ max`.
- The line chart has one series, so its title names it and there is no legend. The hover readout and the table view give exact values.
- Fixed: `[hidden]` is forced to `display:none`, because `.bar` set `display:flex` and kept the history toolbar visible in Live mode.
