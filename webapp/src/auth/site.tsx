// The site the user works in (REQ-018-1 site switcher), remembered per browser.
import { createContext, useContext, useEffect, useState, type ReactNode } from 'react';
import { useSites } from '../api/hooks';
import type { Site } from '../api/types';

interface SiteState { sites: Site[]; site: Site | null; setSite: (id: string) => void; loading: boolean }
const Ctx = createContext<SiteState>({ sites: [], site: null, setSite: () => {}, loading: false });
export const useSite = () => useContext(Ctx);

const KEY = 'cv.site';

export function SiteProvider({ children }: { children: ReactNode }) {
  const q = useSites();
  const [id, setId] = useState<string | null>(() => localStorage.getItem(KEY));
  const sites = q.data ?? [];
  const site = sites.find((s) => s.id === id) ?? sites[0] ?? null;
  useEffect(() => {
    if (site && site.id !== id) setId(site.id);
  }, [site, id]);
  const setSite = (v: string) => { localStorage.setItem(KEY, v); setId(v); };
  return <Ctx.Provider value={{ sites, site, setSite, loading: q.isPending }}>{children}</Ctx.Provider>;
}
