// The map (SPEC-018 D3): MapLibre GL with a local background-only style (no tile server, no
// glyphs, no external requests) and deck.gl drawing every layer. Loaded only by map routes
// (REQ-018-10). MapLibre's keyboard handler gives arrow-key pan and +/- zoom (REQ-018-10).
import { useEffect, useRef } from 'react';
import * as maplibregl from 'maplibre-gl';
import 'maplibre-gl/dist/maplibre-gl.css';
// MapLibre 6 loads its worker from a file next to its own module, which a bundle does not have:
// ship the worker as an asset of this app and point MapLibre at it (served by the gateway).
import workerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?url';
import { MapboxOverlay } from '@deck.gl/mapbox';
import type { Layer } from '@deck.gl/core';

export interface MapPointer {
  lngLat: [number, number];
  px: [number, number];
  /** Screen position of a WGS84 point, for hit tests in pixels. */
  project: (lngLat: [number, number]) => [number, number];
}

export interface MapViewProps {
  layers: Layer[];
  /** [[west, south], [east, north]]; the view fits it when fitKey changes. */
  box: [[number, number], [number, number]];
  fitKey: string;
  label: string;
  onHover?: (p: MapPointer | null) => void;
  onClick?: (p: MapPointer) => void;
  cursor?: string;
  children?: React.ReactNode;
}

maplibregl.setWorkerUrl(workerUrl);

const STYLE: maplibregl.StyleSpecification = {
  version: 8,
  sources: {},
  layers: [{ id: 'background', type: 'background', paint: { 'background-color': '#f9f9f9' } }],
};

export default function MapView({ layers, box, fitKey, label, onHover, onClick, cursor, children }: MapViewProps) {
  const el = useRef<HTMLDivElement>(null);
  const map = useRef<maplibregl.Map | null>(null);
  const overlay = useRef<MapboxOverlay | null>(null);
  const handlers = useRef({ onHover, onClick });
  handlers.current = { onHover, onClick };

  useEffect(() => {
    const m = new maplibregl.Map({
      container: el.current!,
      style: STYLE,
      bounds: box,
      fitBoundsOptions: { padding: 28 },
      maxZoom: 25,
      renderWorldCopies: false,
      attributionControl: false,
      dragRotate: false,
      pitchWithRotate: false,
      touchPitch: false,
    });
    m.touchZoomRotate.disableRotation();
    m.addControl(new maplibregl.NavigationControl({ showCompass: false }), 'top-right');
    const ov = new MapboxOverlay({ interleaved: false, layers: [] });
    m.addControl(ov);
    const project = (ll: [number, number]): [number, number] => { const q = m.project(ll); return [q.x, q.y]; };
    const pt = (e: maplibregl.MapMouseEvent): MapPointer => ({ lngLat: [e.lngLat.lng, e.lngLat.lat], px: [e.point.x, e.point.y], project });
    m.on('mousemove', (e) => handlers.current.onHover?.(pt(e)));
    m.on('mouseout', () => handlers.current.onHover?.(null));
    m.on('click', (e) => handlers.current.onClick?.(pt(e)));
    map.current = m;
    overlay.current = ov;
    return () => {
      m.remove();
      map.current = null;
      overlay.current = null;
    };
    // The map is created once; box changes are applied by the fit effect.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    overlay.current?.setProps({ layers });
  }, [layers]);

  useEffect(() => {
    map.current?.fitBounds(box, { padding: 28, animate: false });
    // fitKey says when the box is a new place, not a re-render of the same one.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [fitKey]);

  useEffect(() => {
    const c = map.current?.getCanvas();
    if (c) c.style.cursor = cursor ?? '';
  }, [cursor]);

  return (
    <div className="mapview">
      <div ref={el} className="mapcanvas" role="application" aria-label={`${label}. Arrow keys pan, plus and minus zoom.`} />
      {children}
    </div>
  );
}
