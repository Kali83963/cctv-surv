// Sign-in state for the prototype UI (SPEC-013 REQ-013-9). The page never sees a token: the
// gateway keeps them and the browser holds only an HttpOnly session cookie. Hiding a control is
// a convenience; the gateway enforces every permission itself.
'use strict';

const CV = {
  me: null,

  // Sends the browser to sign in and come back to this page.
  login() {
    location.assign(`/auth/login?return_to=${encodeURIComponent(location.pathname + location.search)}`);
  },

  // fetch that signs in again when the session has ended (401).
  async fetch(path, opts) {
    const r = await fetch(path, opts);
    if (r.status === 401) {
      CV.login();
      throw new Error('Signing in…');
    }
    return r;
  },

  can(perm) { return !!CV.me && CV.me.permissions.includes(perm); },

  // Loads the caller's identity and shows it, with a sign-out button, in slot.
  async whoami(slot) {
    const r = await CV.fetch('/v1/me');
    if (!r.ok) throw new Error(`Could not load your account (${r.status})`);
    CV.me = await r.json();
    if (slot) {
      const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
      const roles = CV.me.roles.length ? CV.me.roles.join(', ') : 'no role';
      slot.innerHTML = CV.me.auth_mode === 'off'
        ? `<span class="warn" title="The API is open: AUTH_MODE=off is for tests and tools only">⚠ Sign-in off (development)</span>`
        : `<span title="${esc(CV.me.username)}">${esc(CV.me.name || CV.me.username)}</span>
           <span class="muted">${esc(roles)}</span>
           <form method="post" action="/auth/logout"><button type="submit">Sign out</button></form>`;
    }
    return CV.me;
  },
};
