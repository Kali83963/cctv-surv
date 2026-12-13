// REQ-018-10: the API client. REQ-018-1: a 401 signs in and comes back to the same URL.
import { describe, expect, it, vi } from 'vitest';
import { ApiError, Client, SigningIn, TENANT_HEADER, loginURL, parseEvent } from './client';

function mem() {
  const m = new Map<string, string>();
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) };
}
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

describe('Client', () => {
  it('returns JSON on 2xx', async () => { // REQ-018-10
    const c = new Client({ fetch: async () => json(200, { a: 1 }), login: () => {}, here: () => '/' });
    expect(await c.get('/v1/x')).toEqual({ a: 1 });
  });

  it('turns an error answer into ApiError with status and body', async () => { // REQ-018-10
    const c = new Client({ fetch: async () => json(409, { error: 'id taken' }), login: () => {}, here: () => '/' });
    const e = (await c.get('/v1/x').catch((x: unknown) => x)) as ApiError;
    expect(e).toBeInstanceOf(ApiError);
    expect(e.status).toBe(409);
    expect(e.message).toBe('id taken');
  });

  it('signs in on 401 and returns to the same URL', async () => { // REQ-018-1
    const login = vi.fn();
    const c = new Client({ fetch: async () => json(401, {}), login, here: () => '/floors/lib-g?mode=hist' });
    await expect(c.get('/v1/me')).rejects.toBeInstanceOf(SigningIn);
    expect(login).toHaveBeenCalledWith('/floors/lib-g?mode=hist');
    expect(loginURL('/floors/lib-g?mode=hist')).toBe('/auth/login?return_to=%2Ffloors%2Flib-g%3Fmode%3Dhist');
  });

  it('sends the tenant header only when a tenant is chosen', async () => { // REQ-018-1, SPEC-017 REQ-017-6
    const seen: (string | null)[] = [];
    const c = new Client({
      fetch: async (_u, init) => { seen.push(new Headers(init?.headers).get(TENANT_HEADER)); return json(200, {}); },
      login: () => {}, here: () => '/', storage: mem(),
    });
    await c.get('/v1/sites');
    c.actingTenant = 'ned';
    await c.get('/v1/sites');
    c.actingTenant = null;
    await c.get('/v1/sites');
    expect(seen).toEqual([null, 'ned', null]);
  });

  it('sends JSON bodies and raw files', async () => { // REQ-018-10
    const seen: { ct: string | null; body: unknown }[] = [];
    const c = new Client({ fetch: async (_u, init) => { seen.push({ ct: new Headers(init?.headers).get('Content-Type'), body: init?.body }); return json(200, {}); }, login: () => {}, here: () => '/' });
    await c.send('PUT', '/v1/x', { a: 1 });
    await c.send('POST', '/v1/plan', new Blob(['x'], { type: 'image/png' }));
    expect(seen[0]).toEqual({ ct: 'application/json', body: '{"a":1}' });
    expect(seen[1].ct).toBe('image/png');
  });

  it('reads server-sent events from a fetch stream', async () => { // REQ-018-3 live
    const body = new ReadableStream<Uint8Array>({
      start(ctl) {
        const e = new TextEncoder();
        ctl.enqueue(e.encode(': waiting\n\ndata: {"total":1}\n\nda'));
        ctl.enqueue(e.encode('ta: {"total":2}\n\n'));
        ctl.close();
      },
    });
    const c = new Client({ fetch: async () => new Response(body, { status: 200 }), login: () => {}, here: () => '/' });
    const got: string[] = [];
    await new Promise<void>((done) => { c.stream('/v1/floors/f/live', (d) => got.push(d), () => done()); });
    expect(got).toEqual(['{"total":1}', '{"total":2}']);
  });

  it('parses event blocks', () => {
    expect(parseEvent(': ping')).toBeNull();
    expect(parseEvent('data: a\ndata: b')).toBe('a\nb');
    expect(parseEvent('data:x')).toBe('x');
  });
});
