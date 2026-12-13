// Campus Vision web app (SPEC-018).
import { StrictMode, Suspense, lazy } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter, Route, Routes } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError, SigningIn } from './api/client';
import { MeProvider } from './auth/me';
import { SiteProvider } from './auth/site';
import { Shell } from './components/Shell';
import Cameras from './pages/Cameras';
import Admin, { AuditPage, SitesPage, TenantsPage } from './pages/Admin';
import Analytics from './pages/Analytics';
import { CampusPlaceholder, FootagePlaceholder } from './pages/Placeholders';
import './styles.css';

// Map routes load MapLibre and deck.gl on demand (REQ-018-10).
const FloorView = lazy(() => import('./pages/Floors'));
const FloorsIndex = lazy(() => import('./pages/Floors').then((m) => ({ default: m.FloorsIndex })));
const CameraDetail = lazy(() => import('./pages/CameraDetail'));
const AddCamera = lazy(() => import('./pages/AddCamera'));
const Calibrate = lazy(() => import('./pages/Calibrate'));
const FloorEditor = lazy(() => import('./pages/FloorEditor'));

const qc = new QueryClient({
  defaultOptions: {
    queries: {
      retry: (n, e) => !(e instanceof SigningIn) && !(e instanceof ApiError && e.status < 500) && n < 2,
      refetchOnWindowFocus: false,
    },
  },
});

function SignInFailed({ err }: { err: unknown }) {
  if (err instanceof SigningIn) return <p className="center muted">Signing in…</p>;
  return (
    <div className="center">
      <h1>Campus Vision</h1>
      <p>Could not load your account: {err instanceof Error ? err.message : String(err)}</p>
      <p><a href="/classic/">Classic UI</a></p>
    </div>
  );
}

const page = (el: React.ReactNode) => <Suspense fallback={<p className="page muted">Loading…</p>}>{el}</Suspense>;

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <QueryClientProvider client={qc}>
      <BrowserRouter>
        <MeProvider fallback={(e) => <SignInFailed err={e} />}>
          <SiteProvider>
            <Routes>
              <Route element={<Shell />}>
                <Route path="/" element={null} />
                <Route path="/campus" element={<CampusPlaceholder />} />
                <Route path="/floors" element={page(<FloorsIndex />)} />
                <Route path="/floors/:floorId" element={page(<FloorView />)} />
                <Route path="/cameras" element={<Cameras />} />
                <Route path="/cameras/new" element={page(<AddCamera />)} />
                <Route path="/cameras/:cameraId" element={page(<CameraDetail />)} />
                <Route path="/calibrate/:cameraId" element={page(<Calibrate />)} />
                <Route path="/editor/:floorId" element={page(<FloorEditor />)} />
                <Route path="/footage" element={<FootagePlaceholder />} />
                <Route path="/analytics" element={<Analytics />} />
                <Route path="/admin" element={<Admin />} />
                <Route path="/admin/audit" element={<AuditPage />} />
                <Route path="/admin/tenants" element={<TenantsPage />} />
                <Route path="/admin/sites" element={<SitesPage />} />
                <Route path="*" element={<div className="page"><h1>Not found</h1></div>} />
              </Route>
            </Routes>
          </SiteProvider>
        </MeProvider>
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>,
);
