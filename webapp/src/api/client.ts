// The one API client (SPEC-018 D2). It uses the gateway's HttpOnly session cookie: the app never
// sees a token (SPEC-013). A 401 sends the browser to sign in and back to the same URL
// (REQ-018-1). Platform admins act in a chosen tenant through X-CV-Tenant (SPEC-017 REQ-017-6).

export class ApiError extends Error {
  status: number;
  body: Record<string, unknown>;
  constructor(status: number, message: string, body: Record<string, unknown>) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

/** Thrown after a 401 once the browser has been sent to sign in; callers show nothing. */
export class SigningIn extends Error {
  constructor() {
    super('Signing in…');
  }
}

export const TENANT_HEADER = 'X-CV-Tenant';
const TENANT_KEY = 'cv.tenant';

export interface ClientDeps {
  fetch: typeof fetch;
  /** Navigates to sign-in; returnTo is a same-origin path. */
  login: (returnTo: string) => void;
  /** The current path and query, used as return_to. */
  here: () => string;
  storage?: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
}

export function loginURL(returnTo: string): string {
  return `/auth/login?return_to=${encodeURIComponent(returnTo)}`;
}

export class Client {
  private d: ClientDeps;
  constructor(deps: ClientDeps) {
    this.d = deps;
  }

  /** The tenant a platform admin acts in, or null for the user's own. */
  get actingTenant(): string | null {
    return this.d.storage?.getItem(TENANT_KEY) ?? null;
  }
  set actingTenant(id: string | null) {
    if (!this.d.storage) return;
    if (id) this.d.storage.setItem(TENANT_KEY, id);
    else this.d.storage.removeItem(TENANT_KEY);
  }

  login(): void {
    this.d.login(this.d.here());
  }

  /** fetch with the tenant header; a 401 signs in again. Other statuses are returned. */
  async raw(path: string, init: RequestInit = {}): Promise<Response> {
    const headers = new Headers(init.headers);
    const t = this.actingTenant;
    if (t && !headers.has(TENANT_HEADER)) headers.set(TENANT_HEADER, t);
    const r = await this.d.fetch(path, { credentials: 'same-origin', ...init, headers });
    if (r.status === 401) {
      this.login();
      throw new SigningIn();
    }
    return r;
  }

  /** A request whose non-2xx answer becomes an ApiError carrying the JSON body. */
  async req(path: string, init: RequestInit = {}): Promise<Response> {
    const r = await this.raw(path, init);
    if (!r.ok) {
      const body = (await r.json().catch(() => ({}))) as Record<string, unknown>;
      const msg = typeof body.error === 'string' ? body.error : `${r.status} ${r.statusText}`;
      throw new ApiError(r.status, msg, body);
    }
    return r;
  }

  async get<T>(path: string): Promise<T> {
    return (await this.req(path)).json() as Promise<T>;
  }

  async send<T>(method: 'POST' | 'PUT' | 'DELETE', path: string, body?: unknown): Promise<T> {
    const init: RequestInit = { method };
    if (body !== undefined) {
      if (body instanceof Blob) {
        init.body = body;
        init.headers = { 'Content-Type': body.type || 'application/octet-stream' };
      } else {
        init.body = JSON.stringify(body);
        init.headers = { 'Content-Type': 'application/json' };
      }
    }
    return (await this.req(path, init)).json() as Promise<T>;
  }

  /** An image (snapshot, plan) as an object URL, with the response headers. */
  async blob(path: string): Promise<{ url: string; headers: Headers }> {
    const r = await this.req(path);
    return { url: URL.createObjectURL(await r.blob()), headers: r.headers };
  }

  /**
   * Server-Sent Events over fetch, so the stream carries the tenant header and a 401 signs in.
   * EventSource can set neither. Returns a stop function. onError is called once when the
   * stream ends for any reason other than stop().
   */
  stream(path: string, onData: (data: string) => void, onError: (e: unknown) => void): () => void {
    const ctl = new AbortController();
    let stopped = false;
    (async () => {
      const r = await this.req(path, { signal: ctl.signal, headers: { Accept: 'text/event-stream' } });
      if (!r.body) throw new Error('no stream body');
      const reader = r.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += value;
        let i: number;
        while ((i = buf.indexOf('\n\n')) >= 0) {
          const ev = buf.slice(0, i);
          buf = buf.slice(i + 2);
          const data = parseEvent(ev);
          if (data !== null) onData(data);
        }
      }
      throw new Error('stream ended');
    })().catch((e) => {
      if (!stopped && !(e instanceof SigningIn)) onError(e);
    });
    return () => {
      stopped = true;
      ctl.abort();
    };
  }
}

/** The data of one SSE event block, or null for a comment-only block. */
export function parseEvent(block: string): string | null {
  const data: string[] = [];
  for (const line of block.split('\n')) {
    if (line.startsWith('data:')) data.push(line.slice(line[5] === ' ' ? 6 : 5));
  }
  return data.length ? data.join('\n') : null;
}

export const api = new Client({
  fetch: (...a) => fetch(...a),
  login: (ret) => location.assign(loginURL(ret)),
  here: () => location.pathname + location.search,
  storage: typeof sessionStorage === 'undefined' ? undefined : sessionStorage,
});

export const enc = encodeURIComponent;
