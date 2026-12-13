// The signed-in user (REQ-018-1): /v1/me, permissions, and the tenant a platform admin acts in.
import { createContext, useContext, type ReactNode } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import type { Me, Permission } from '../api/types';

interface MeState {
  me: Me;
  can: (p: Permission) => boolean;
  /** Platform admins only: act in another tenant (null: your own). */
  setTenant: (id: string | null) => void;
}

const Ctx = createContext<MeState | null>(null);

export function useMe(): MeState {
  const v = useContext(Ctx);
  if (!v) throw new Error('useMe outside MeProvider');
  return v;
}

export function MeProvider({ children, fallback }: { children: ReactNode; fallback: (err: unknown) => ReactNode }) {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ['me'], queryFn: () => api.get<Me>('/v1/me'), staleTime: 60_000, retry: false });
  if (q.isPending) return <p className="center muted">Loading…</p>;
  if (q.isError) return <>{fallback(q.error)}</>;
  const me = q.data;
  const value: MeState = {
    me,
    can: (p) => me.permissions.includes(p),
    setTenant: (id) => {
      api.actingTenant = id;
      // Every cached answer belonged to the other tenant: reset them all and refetch what is shown.
      void qc.resetQueries();
    },
  };
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

/** Test helper and storybook-style provider with a fixed user. */
export function StaticMe({ me, children }: { me: Me; children: ReactNode }) {
  const value: MeState = { me, can: (p) => me.permissions.includes(p), setTenant: () => {} };
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}
