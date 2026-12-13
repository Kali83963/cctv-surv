import { useEffect, useState } from 'react';
import { api, enc } from '../api/client';
import type { Floor } from '../api/types';
import { NOMINAL, type Placement } from '../lib/geo';

/** The floor's plan image (REQ-016-11), loaded through the client so it carries the tenant. */
export function usePlanImage(f: Floor | undefined, needTransform = true): HTMLImageElement | null {
  const [img, setImg] = useState<{ key: string; img: HTMLImageElement } | null>(null);
  const key = f?.plan && (!needTransform || f.plan.transform) ? `${f.id}@${f.plan.updated_at}` : '';
  useEffect(() => {
    if (!key || !f) return;
    let alive = true;
    let url = '';
    api.blob(`/v1/floors/${enc(f.id)}/plan/image?v=${enc(f.plan!.updated_at)}`).then((b) => {
      url = b.url;
      const im = new Image();
      im.onload = () => { if (alive) setImg({ key, img: im }); };
      im.src = b.url;
    }).catch(() => {});
    return () => { alive = false; if (url) URL.revokeObjectURL(url); };
    // f is read for its id, which the key holds.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);
  return img && img.key === key ? img.img : null;
}

/** Where a floor sits in WGS84. Floors are placed by SPEC-019 (REQ-019-2); until then nominal. */
export function placementOf(f: Floor | undefined): Placement {
  const p = (f as unknown as { placement?: Placement } | undefined)?.placement;
  return p ?? NOMINAL;
}
