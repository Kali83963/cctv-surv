// JSON shapes of the gateway's handlers (SPEC-018 D2). Written by hand from the Go structs:
// internal/store (mapdata.go, analytics.go, floors.go, auth.go, tenant.go), internal/mapsvc,
// internal/floorplan, internal/onvif, internal/recording and cmd/api-gateway.

export type Permission =
  | 'authenticated'
  | 'aggregates:read'
  | 'live:read'
  | 'video:view'
  | 'config:write'
  | 'audit:read'
  | 'tenants:admin';

export interface TenantRef { id: string; name: string; timezone: string }

export interface Tenant {
  id: string;
  name: string;
  timezone: string;
  created_at: string;
  disabled_at: string | null;
}

export interface Me {
  subject: string;
  username: string;
  name: string;
  roles: string[];
  permissions: Permission[];
  scope: string[];
  method: 'session' | 'bearer' | 'off';
  auth_mode: string;
  tenant: TenantRef | null;
  acting_from?: string;
  tenants?: Tenant[]; // platform admins only
}

export interface FloorSummary { id: string; name: string; level: number }
export interface Building { id: string; name: string; floors: FloorSummary[] }
export interface Site { id: string; name: string; timezone: string; buildings: Building[] }

export interface Point { x: number; y: number }
export interface Correspondence { image: Point; world: Point }
export type Homography = number[]; // 9 values, row-major, image px → floor m

export interface CameraPose {
  x: number; y: number; height_m: number; yaw_deg: number; tilt_deg: number; hfov_deg: number;
  image_w: number; image_h: number;
}

export interface CameraHealth {
  status: 'online' | 'connecting' | 'offline';
  fps: number;
  bitrate_kbps: number;
  codec: string;
  width: number;
  height: number;
  last_frame_at: string | null;
  reconnects: number;
  last_error: string;
  updated_at: string;
}

export interface RecordingWindow { days: string[]; from: string; to: string }
export interface RecordingInfo {
  mode: 'off' | 'continuous' | 'scheduled';
  schedule: RecordingWindow[] | null;
  retention_days: number;
  status: 'recording' | 'idle' | 'stalled' | 'error' | 'off' | string;
  last_segment_end: string | null;
  oldest_segment_start: string | null;
  bytes: number;
  bytes_per_day: number;
}

// GeoJSON as the store returns it (floor metres, SRID 0).
export interface GeoPolygon { type: 'Polygon'; coordinates: number[][][] }
export interface GeoMultiPolygon { type: 'MultiPolygon'; coordinates: number[][][][] }
export interface GeoCollection { type: 'GeometryCollection'; geometries: GeoAny[] }
export interface GeoMultiLine { type: 'MultiLineString'; coordinates: number[][][] }
export interface GeoLine { type: 'LineString'; coordinates: number[][] }
export type GeoAny = GeoPolygon | GeoMultiPolygon | GeoCollection | GeoMultiLine | GeoLine;

export interface Camera {
  id: string;
  site_id: string;
  floor_id: string;
  name: string;
  vendor: string;
  model: string;
  stream_url: string;
  status: string;
  analytics_fps: number;
  position: Point;
  pose?: CameraPose;
  homography: Homography;
  image_w: number;
  image_h: number;
  max_range_m: number;
  fov: GeoAny | null;
  calibration_error_m: number | null;
  calibration_points: Correspondence[] | null;
  roi: Point[] | null;
  simulated: boolean;
  health?: CameraHealth;
  has_credentials: boolean;
  recording: RecordingInfo | null;
}

export interface Zone {
  id: string;
  floor_id: string;
  name: string;
  kind: string;
  capacity: number;
  geometry: GeoAny;
}

export type PlanTransform = [number, number, number, number, number, number];

export interface PlanMeta {
  content_type: string;
  width_px: number;
  height_px: number;
  transform: PlanTransform | null;
  kind?: 'similarity' | 'affine';
  points?: ControlPoint[];
  rms_error_m: number | null;
  updated_at: string;
}

export interface Floor {
  id: string;
  building_id: string;
  site_id: string;
  tenant_id: string;
  name: string;
  level: number;
  origin_x: number;
  origin_y: number;
  width_m: number;
  height_m: number;
  cell_m: number;
  walls: GeoAny | null;
  walkable: GeoAny | null;
  zones: Zone[];
  cameras: Camera[];
  version: number;
  plan: PlanMeta | null;
}

export interface BandAreas { good: number; fair: number; poor: number }

export interface ZoneCoverage {
  zone_id: string;
  name: string;
  coverage_pct: number;
  quality_area_m2?: BandAreas;
}

export interface CameraRange {
  camera_id: string;
  max_range_m: number;
  suggested_max_range_m: number | null;
}

export interface Coverage {
  floor_id: string;
  walkable_area_m2: number;
  covered_area_m2: number;
  coverage_pct: number;
  overlap_area_m2: number;
  union: GeoAny | null;
  blind_spots: GeoAny | null;
  zones: ZoneCoverage[];
  quality_area_m2?: BandAreas;
  cameras?: CameraRange[];
}

export interface GridDef { origin_x: number; origin_y: number; cell_m: number; nx: number; ny: number }
export type QualityBand = 'good' | 'fair' | 'poor';
/** [ix, iy, camera_id, person_px_detector, band] */
export type QualityCell = [number, number, string, number, QualityBand];

export interface Quality {
  floor_id: string;
  grid: GridDef;
  detector_input_px: number;
  thresholds: { good_px: number; fair_px: number };
  cells: QualityCell[];
  area_m2: BandAreas;
}

export interface HeatCell { ix: number; iy: number; value: number; vx?: number; vy?: number }

export interface Heatmap {
  floor_id: string;
  metric: 'occupancy' | 'dwell' | 'flow';
  unit: string;
  from: string;
  to: string;
  job_id: string;
  tier: string;
  frames: number;
  cell_m: number;
  max: number;
  cells: HeatCell[];
}

export interface SeriesPoint { t: string; value: number }
export interface TimeSeries {
  floor_id: string;
  step_s: number;
  tier: string;
  total: SeriesPoint[];
  zones: Record<string, SeriesPoint[]>;
}

export interface Job {
  id: string;
  kind: string;
  site_id: string;
  floor_id: string;
  from: string;
  to: string;
  status: string;
  progress: number;
  created_at: string;
  finished_at: string | null;
}

export interface AuditRecord {
  id: number;
  ts: string;
  actor_sub: string;
  actor_name: string;
  action: string;
  resource: string;
  outcome: 'ok' | 'denied' | 'error' | string;
  client_ip: string;
  details: Record<string, unknown> | null;
  tenant_id?: string;
}

export interface ZoneCount { zone_id: string; name: string; count: number; capacity: number }

/** A live frame on /v1/floors/{id}/live (internal/events.LiveFrame). */
export interface LiveFrame {
  v: number;
  floor_id: string;
  ts_ms: number;
  cell_m: number;
  cells: [number, number, number][] | null; // [ix, iy, count]
  zones: ZoneCount[] | null;
  total: number;
}

export interface CalibrationResult {
  homography: Homography;
  rms_error_m: number;
  errors_m: number[];
  without_rms_m: number[] | null;
  fov: GeoAny | null;
  dry_run: boolean;
}

export interface RecordedIntervals {
  camera_id: string;
  from: string;
  to: string;
  intervals: { start: string; end: string }[] | null;
}

export interface OnvifProfile {
  token: string;
  name: string;
  encoding: string;
  width: number;
  height: number;
  fps: number;
  bitrate_kbps: number;
  stream_uri: string;
  snapshot_uri?: string;
  error?: string;
}

export interface OnvifDevice {
  address: string;
  manufacturer: string;
  model: string;
  firmware: string;
  serial: string;
  hardware_id: string;
  clock_offset_s: number;
  media_address: string;
  profiles: OnvifProfile[];
  main_profile: string;
  analytics_profile: string;
}

export interface DiscoveredDevice {
  endpoint_ref: string;
  xaddrs: string[];
  name?: string;
  hardware?: string;
  scopes?: string[];
}

/** POST /v1/cameras body (mapsvc.CameraInput). The password is write-only. */
export interface CameraInput {
  id: string;
  site_id?: string;
  floor_id: string;
  name: string;
  vendor?: string;
  model?: string;
  stream_url?: string;
  analytics_fps?: number;
  max_range_m?: number;
  simulated?: boolean;
  username?: string;
  password?: string;
  clear_credentials?: boolean;
  pose?: CameraPose;
  homography?: Homography;
  position?: Point;
  image_w?: number;
  image_h?: number;
}

// ---- floor editor (SPEC-016) ----

export type Wall = [number, number, number, number];
export interface EditZone { id: string; name: string; kind: string; capacity: number; polygon: [number, number][] }
export interface GridSpec { origin_x: number; origin_y: number; width_m: number; height_m: number; cell_m: number }
export interface Geometry { floor_id: string; version: number; grid: GridSpec; walls: Wall[]; zones: EditZone[] }

export interface Problem { item: 'wall' | 'zone' | 'grid' | 'floor'; index: number; message: string }
export interface GeometrySaved {
  version: number;
  fovs_recomputed: number;
  change: { walls_before: number; walls_after: number; zones_added: number; zones_removed: number; zones_changed: number };
  warnings: string[] | null;
}

export interface ControlPoint { source: Point; floor: Point | null }
export interface GeorefFit {
  transform: PlanTransform;
  kind: 'similarity' | 'affine';
  rms_error_m: number;
  errors_m: number[];
  without_rms_m: number[] | null;
}

export interface ImportResult {
  walls: Wall[];
  zones: EditZone[];
  format: string;
  metres_per_unit?: number;
  layers?: Record<string, number>;
  wall_layers?: string[];
  entities: Record<string, number>;
  ignored: Record<string, number>;
  warnings: string[];
  walls_outside: number[];
  zones_outside: number[];
}
