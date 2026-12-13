// Campus and footage need SPEC-019's endpoints (site map, footage index and jobs). Until that
// PR, the campus page lists the site's buildings and floors (REQ-018-2's "click a building,
// open a floor"), and footage says what is coming. Both are wired up in the SPEC-019 PR.
import { Link } from 'react-router';
import { useSite } from '../auth/site';
import { enc } from '../api/client';

export function CampusPlaceholder() {
  const { site } = useSite();
  return (
    <div className="page">
      <h1>Campus{site ? `: ${site.name}` : ''}</h1>
      <p className="placeholder">
        The campus map (outline, buildings by occupancy, paths, grounds and outdoor cameras) needs the site
        map API of SPEC-019 and arrives with it. Until then, pick a building below to open its floors.
      </p>
      <div className="cards" style={{ marginTop: 16 }}>
        {(site?.buildings ?? []).map((b) => (
          <section className="card" key={b.id}>
            <h2>{b.name}</h2>
            <ul className="covzones">
              {[...b.floors].sort((x, y) => x.level - y.level).map((f) => (
                <li key={f.id}><Link to={`/floors/${enc(f.id)}`}>{f.name}</Link><span className="muted">level {f.level}</span></li>
              ))}
              {!b.floors.length && <li className="muted">No floors yet.</li>}
            </ul>
          </section>
        ))}
      </div>
    </div>
  );
}

export function FootagePlaceholder() {
  return (
    <div className="page">
      <h1>Footage</h1>
      <p className="placeholder">
        The footage browser (files per source with times, duration, size and linked camera), analysis jobs
        and the player need the footage index of SPEC-019 and arrive with it. Recorded camera video is listed
        per camera on its page under Cameras.
      </p>
      <p><Link to="/analytics">Analysis jobs so far</Link></p>
    </div>
  );
}
