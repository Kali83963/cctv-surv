// TanStack Query hooks over the client (SPEC-018 D2).
import { useQuery } from '@tanstack/react-query';
import { api, enc } from './client';
import type { Camera, Coverage, Floor, Geometry, Job, Quality, Site } from './types';

export const useSites = () => useQuery({ queryKey: ['sites'], queryFn: () => api.get<Site[]>('/v1/sites') });

export const useFloor = (id: string | undefined) =>
  useQuery({ queryKey: ['floor', id], queryFn: () => api.get<Floor>(`/v1/floors/${enc(id!)}`), enabled: !!id });

export const useCoverage = (id: string | undefined) =>
  useQuery({ queryKey: ['coverage', id], queryFn: () => api.get<Coverage>(`/v1/floors/${enc(id!)}/coverage`), enabled: !!id });

export const useQuality = (id: string | undefined, enabled: boolean) =>
  useQuery({ queryKey: ['quality', id], queryFn: () => api.get<Quality>(`/v1/floors/${enc(id!)}/quality`), enabled: !!id && enabled });

export const useGeometry = (id: string | undefined) =>
  useQuery({ queryKey: ['geometry', id], queryFn: () => api.get<Geometry>(`/v1/floors/${enc(id!)}/geometry`), enabled: !!id });

export const useJobs = (refetchMs?: number) =>
  useQuery({ queryKey: ['jobs'], queryFn: () => api.get<Job[]>('/v1/jobs'), refetchInterval: refetchMs });

export const useCamera = (id: string | undefined) =>
  useQuery({ queryKey: ['camera', id], queryFn: () => api.get<Camera>(`/v1/cameras/${enc(id!)}`), enabled: !!id });

/** Every floor the user can see, with its site and building, in list order. */
export interface FloorRef { siteId: string; siteName: string; buildingId: string; buildingName: string; id: string; name: string; level: number }

export function floorRefs(sites: Site[] | undefined, siteId?: string | null): FloorRef[] {
  const out: FloorRef[] = [];
  for (const s of sites ?? []) {
    if (siteId && s.id !== siteId) continue;
    for (const b of s.buildings) for (const f of b.floors) {
      out.push({ siteId: s.id, siteName: s.name, buildingId: b.id, buildingName: b.name, id: f.id, name: f.name, level: f.level });
    }
  }
  return out;
}

/**
 * Every camera on the given floors. The API has no camera list; the floor documents carry
 * their cameras (REQ-003-3), so the table loads each floor (cached per floor).
 */
export function useCamerasOf(floorIds: string[]) {
  return useQuery({
    queryKey: ['cameras-of', floorIds],
    queryFn: async () => {
      const floors = await Promise.all(floorIds.map((id) => api.get<Floor>(`/v1/floors/${enc(id)}`)));
      return floors.flatMap((f) => f.cameras.map((c) => ({ camera: c, floor: f })));
    },
    enabled: floorIds.length > 0,
    refetchInterval: 5000, // health (REQ-009-5)
  });
}
