// Analysis jobs (REQ-018-7, the part today's API serves): progress, status, and a link that
// opens the floor's history on the job.
import { Link } from 'react-router';
import { enc } from '../api/client';
import { floorRefs, useJobs } from '../api/hooks';
import { useSite } from '../auth/site';
import { dateTime } from '../lib/format';
import { STATUS } from '../lib/palette';

const JOB_STATE: Record<string, { color: string; icon: string; label: string }> = {
  running: { color: '#257de0', icon: '▶', label: 'Running' },
  done: { ...STATUS.ok, label: 'Done' },
  finished: { ...STATUS.ok, label: 'Done' },
  failed: { ...STATUS.full, label: 'Failed' },
  error: { ...STATUS.full, label: 'Failed' },
};

export default function Analytics() {
  const q = useJobs(5000);
  const { sites } = useSite();
  const floors = new Map(floorRefs(sites).map((f) => [f.id, f]));
  const jobs = q.data ?? [];
  return (
    <div className="page">
      <h1>Analysis jobs</h1>
      {q.isError && <p>{(q.error as Error).message}</p>}
      {!q.isPending && !jobs.length && <p className="muted">No jobs yet. Replays of recorded footage appear here.</p>}
      {jobs.length > 0 && (
        <table className="list">
          <thead><tr><th>Job</th><th>Floor</th><th>Footage time</th><th>Status</th><th>Progress</th><th /></tr></thead>
          <tbody>
            {jobs.map((j) => {
              const st = JOB_STATE[j.status] ?? { color: '#6b7280', icon: '○', label: j.status };
              const f = floors.get(j.floor_id);
              return (
                <tr key={j.id}>
                  <td>{j.id}<div className="muted">{j.kind} · created {dateTime(j.created_at)}</div></td>
                  <td>{f ? `${f.buildingName} › ${f.name}` : j.floor_id}</td>
                  <td>{dateTime(j.from)} → {new Date(j.to).toLocaleTimeString()}</td>
                  <td><span className="badge"><span style={{ color: st.color }} aria-hidden="true">{st.icon}</span> {st.label}</span></td>
                  <td>
                    <div className="progress" role="progressbar" aria-valuenow={Math.round(j.progress * 100)} aria-valuemin={0} aria-valuemax={100}><i style={{ width: `${j.progress * 100}%` }} /></div>
                    <span className="muted">{Math.round(j.progress * 100)} %</span>
                  </td>
                  <td><Link to={`/floors/${enc(j.floor_id)}?mode=hist&job=${enc(j.id)}&from=${enc(j.from)}&to=${enc(j.to)}`}>Open history</Link></td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </div>
  );
}
