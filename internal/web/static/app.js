// MailDaemon single-page app: routing, layout and every view.
import {
  h, api, ApiError, setAuthErrorHandler, toast, field, bindForm, formError, passwordsMatch,
  openDialog, confirmAction, fmtDate, fmtDateTime, fmtAgo, describeAgent, getTheme, setTheme, getAccent, setAccent, accents, onColor,
} from "./lib.js";
import { mailView } from "./mail/index.js";
import { aiSettingsCard } from "./mail/ai.js";
import { icon, iconButton, popover } from "./ui.js";
import { activityChip, stopActivity } from "./activity.js";
import { securityCard, mfaLoginStep, passkeySignIn } from "./security.js";

// me is the effective user: for a platform administrator working in an
// organization, its tenant and role are those of the membership.
const state = { boot: null, me: null, minPw: 12, started: false, platform: false, memberships: [], context: "", mfaRequired: false };

const ROLE_LABEL = {
  platform_admin: "Platform administrator",
  tenant_admin: "Administrator",
  user: "Member",
};

// ---- routing ----

// Every page is one click away in the top bar; every action is one more click.
const PLATFORM_ROUTES = [
  { path: "/organizations", title: "Organizations", icon: "domain", view: organizationsView },
  { path: "/system", title: "System settings", icon: "tune", view: systemSettingsView },
  { path: "/system/activity", title: "System activity", icon: "history", view: (main) => activityView(main, true) },
];
const ORG_ROUTES = {
  tenant_admin: [
    { path: "/mail", title: "Mail", icon: "email-outline", view: mailView },
    { path: "/users", title: "Users", icon: "account-multiple-outline", view: usersView },
    { path: "/settings", title: "Settings", icon: "cog-outline", view: tenantSettingsView },
    { path: "/activity", title: "Activity", icon: "history", view: (main) => activityView(main, false) },
  ],
  user: [
    { path: "/mail", title: "Mail", icon: "email-outline", view: mailView },
  ],
};
const ACCOUNT_ROUTE = { path: "/account", title: "Account", icon: "account-cog-outline", view: accountView };
const CONSENT_PATH = "/oauth/consent";

// routesFor lists the pages of the organization the user works in, then, for
// platform administrators, the system pages.
function routesFor() {
  const org = (ORG_ROUTES[state.me.role] || []).map((r) => ({ ...r, org: true }));
  return state.platform ? org.concat(PLATFORM_ROUTES) : org;
}

function navigate(path, replace = false) {
  if (location.pathname !== path) history[replace ? "replaceState" : "pushState"](null, "", path);
  render();
}

function onLinkClick(e) {
  const a = e.target.closest("a[href^='/']");
  if (!a || a.target || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  e.preventDefault();
  navigate(a.getAttribute("href"));
}

function onAuthError(err) {
  if (!state.started) return;
  if (err.code === "unauthenticated") {
    state.me = null;
    stopActivity();
    toast("Your session has ended. Sign in again.", "bad");
  } else if (err.code === "mfa_setup_required") {
    state.mfaRequired = true;
  } else if (state.me) {
    state.me.must_change_password = true;
  }
  render();
}

async function loadSession() {
  state.boot = await api("GET", "/bootstrap");
  state.me = null;
  if (state.boot.setup_required) return;
  try {
    const r = await api("GET", "/me");
    state.me = r.user;
    state.minPw = r.min_password_length;
    state.platform = r.platform_admin;
    state.memberships = r.memberships || [];
    state.context = r.context || "";
    state.mfaRequired = r.mfa_required;
  } catch (err) {
    if (err.status !== 401) throw err;
  }
}

function mount(node) {
  const app = document.getElementById("app");
  app.replaceChildren(node);
}

function setTitle(title) {
  const name = state.boot?.instance_name || "MailDaemon";
  document.title = title ? `${title} · ${name}` : name;
}

function render() {
  const path = location.pathname;
  if (state.boot.setup_required) {
    if (path !== "/setup") history.replaceState(null, "", "/setup");
    setTitle("Setup");
    return mount(setupView());
  }
  if (!state.me) {
    if (path !== "/login") {
      if (path !== "/" && path !== "/setup") sessionStorage.setItem("after-login", path + (path === CONSENT_PATH ? location.search : ""));
      history.replaceState(null, "", "/login");
    }
    setTitle("Sign in");
    return mount(loginView());
  }
  if (state.me.must_change_password) {
    if (path !== "/change-password") history.replaceState(null, "", "/change-password");
    setTitle("Choose a new password");
    return mount(forcedPasswordView());
  }
  if (state.mfaRequired) {
    if (path !== "/security-setup") history.replaceState(null, "", "/security-setup");
    setTitle("Set up two-factor authentication");
    return mount(forcedMFAView());
  }
  if (path === CONSENT_PATH) {
    setTitle("Connect an AI client");
    return mount(consentView());
  }
  const routes = routesFor();
  let route = path === ACCOUNT_ROUTE.path ? ACCOUNT_ROUTE : routes.find((r) => r.path === path);
  if (!route) {
    route = routes[0] || ACCOUNT_ROUTE;
    history.replaceState(null, "", route.path);
  }
  setTitle(route.title);
  const main = h("main", { id: "main" });
  mount(h("div", { class: route.path === "/mail" ? "layout-wide" : null }, topbar(routes, route), main));
  route.view(main).catch((err) => {
    if (err instanceof ApiError && (err.code === "unauthenticated" || err.code === "password_change_required")) return;
    main.replaceChildren(h("div", { class: "card" }, h("h2", null, "This page could not be loaded"),
      h("p", { class: "muted" }, err.message)));
  });
}

// ---- layout ----

const THEMES = [["system", "Auto", "theme-light-dark"], ["light", "Light", "weather-sunny"], ["dark", "Dark", "weather-night"]];

const hasMail = () => routesFor().some((r) => r.path === "/mail");

// userMenu is the popover of the user button: who is signed in, where they
// work, links to their settings, the theme and signing out.
function userMenu(anchor) {
  const me = state.me;
  popover(anchor, (close) => {
    const link = (ic, label, path, hash) => h("button", { type: "button", class: "menu-item", onclick: () => {
      close();
      navigate(path);
      if (hash) setTimeout(() => document.getElementById(hash)?.scrollIntoView({ behavior: "smooth" }), 300);
    } }, icon(ic), h("span", { class: "menu-label" }, label));
    const themes = h("div", { class: "segmented", role: "group", "aria-label": "Theme" });
    const drawThemes = () => themes.replaceChildren(...THEMES.map(([v, label, ic]) => h("button", {
      type: "button", class: "small" + (getTheme() === v ? " active" : ""), "aria-pressed": String(getTheme() === v), title: `Theme: ${label}`,
      onclick: () => { setTheme(v); drawThemes(); },
    }, icon(ic, { size: 18 }), label)));
    drawThemes();
    const role = state.platform
      ? `Platform administrator${me.tenant_name ? `, ${roleWord(me.role)} in ${me.tenant_name}` : ""}`
      : `${ROLE_LABEL[me.role]}${me.tenant_name ? ` in ${me.tenant_name}` : ""}`;
    return h("div", { class: "user-pop" },
      h("div", { class: "user-card" }, icon("account-circle", { size: 40 }),
        h("div", { class: "user-card-text" }, h("div", { class: "cell-main" }, me.name), h("div", { class: "cell-sub" }, me.email),
          h("div", { class: "cell-sub" }, role))),
      workingIn(close),
      h("div", { class: "menu-sep" }),
      link("account-cog-outline", "Account settings", "/account"),
      link("shield-lock-outline", "Security and two-factor sign-in", "/account", "security"),
      hasMail() ? link("creation", "AI settings", "/account", "ai") : null,
      link("history", "Signed-in devices", "/account", "sessions"),
      h("div", { class: "menu-sep" }),
      h("div", { class: "menu-heading" }, "Theme"), themes,
      h("div", { class: "menu-sep" }),
      h("button", { type: "button", class: "menu-item", onclick: () => { close(); signOut(); } },
        icon("logout"), h("span", { class: "menu-label" }, "Sign out")));
  }, { align: "end", label: "Your account", cls: "user-menu" });
}

// workingIn lets a platform administrator switch organization from the
// user menu (on phones the top bar has no room for the list).
function workingIn(close) {
  if (!state.platform || !state.memberships.length) return null;
  const item = (id, label, disabled) => h("button", { type: "button", class: "menu-item", role: "menuitemradio",
    "aria-checked": String(state.context === id), disabled, onclick: () => {
      close();
      if (state.context !== id) switchContext(id).catch((err) => toast(err.message, "bad"));
    } }, icon(state.context === id ? "check" : id ? "domain" : "tune", { size: 20 }), h("span", { class: "menu-label" }, label));
  return h("div", { class: "working-in" }, h("div", { class: "menu-sep" }), h("div", { class: "menu-heading" }, "Working in"),
    item("", "System administration"),
    state.memberships.map((m) => item(m.tenant_id, `${m.tenant_name} (${roleWord(m.role)})`, m.tenant_disabled)));
}

function topbar(routes, active) {
  const link = (r, i) => [
    i > 0 && r.org !== routes[i - 1].org ? h("span", { class: "nav-sep", "aria-hidden": "true" }) : null,
    h("a", { href: r.path, title: r.title, "aria-current": r === active ? "page" : null },
      icon(r.icon, { size: 20 }), h("span", { class: "nav-label" }, r.title))];
  return h("header", { class: "topbar" + (routes.length > 5 ? " crowded" : "") },
    h("div", { class: "topbar-inner" },
      h("a", { href: routes[0]?.path || "/account", class: "brand" },
        h("img", { src: "/favicon.svg", alt: "" }), h("span", { class: "brand-name" }, state.boot.instance_name)),
      contextSwitcher(),
      h("nav", { class: "nav", "aria-label": "Main" }, routes.map(link)),
      h("div", { class: "topbar-actions" },
        isAdmin() ? activityChip() : null,
        h("button", { type: "button", class: "ghost user-btn", "aria-haspopup": "dialog",
          title: `${state.me.name}: account, settings and sign out`, "aria-label": `${state.me.name}: account menu`,
          onclick: (e) => userMenu(e.currentTarget) },
        icon("account-circle", { size: 26 }), h("span", { class: "user-name" }, state.me.name), icon("chevron-down", { size: 16 })))));
}

// Admins of an organization and platform admins have the activity box.
const isAdmin = () => state.platform || state.me.role === "tenant_admin";

const roleWord = (role) => (role === "tenant_admin" ? "administrator" : "member");

// contextSwitcher lets a platform administrator choose the organization they
// work in, with their own mailboxes there.
function contextSwitcher() {
  if (!state.platform || !state.memberships.length) return null;
  const select = h("select", { class: "context", "aria-label": "Working in", title: "Working in" },
    h("option", { value: "" }, "System administration"),
    state.memberships.map((m) => h("option", { value: m.tenant_id, disabled: m.tenant_disabled },
      `${m.tenant_name} (${roleWord(m.role)})${m.tenant_disabled ? ", disabled" : ""}`)));
  select.value = state.context;
  select.addEventListener("change", () => switchContext(select.value).catch((err) => { toast(err.message, "bad"); select.value = state.context; }));
  return select;
}

async function switchContext(tenantID, path) {
  await api("POST", "/me/context", { tenant_id: tenantID });
  stopActivity(); // it shows the organization the user works in
  await loadSession();
  const m = state.memberships.find((x) => x.tenant_id === tenantID);
  toast(m ? `Working in ${m.tenant_name}.` : "Working in system administration.");
  navigate(path || routesFor()[0].path, true);
}

async function signOut() {
  try { await api("POST", "/auth/logout"); } catch { /* signed out locally either way */ }
  stopActivity();
  state.me = null;
  // The sign-in page may offer more now, such as single sign-on.
  try { state.boot = await api("GET", "/bootstrap"); } catch { /* keep the old one */ }
  navigate("/login", true);
}

function pageHead(title, description, ...actions) {
  return h("div", { class: "page-head" },
    h("div", null, h("h1", null, title), description && h("p", null, description)),
    actions.length ? h("div", { class: "toolbar" }, actions) : null);
}

function authLayout(content, wide = false) {
  const insecure = location.protocol === "http:" && !["localhost", "127.0.0.1", "[::1]"].includes(location.hostname);
  return h("div", { class: "auth" + (wide ? " auth-wide" : "") },
    h("div", { class: "brand" }, h("img", { src: "/favicon.svg", alt: "" }), state.boot.instance_name),
    h("div", { class: "card" },
      insecure && h("div", { class: "banner" },
        "This connection is not encrypted (HTTP). Passwords cross the network in clear text. Use HTTPS outside a trusted network."),
      content));
}

// tempPasswordField is a visible password input with a Generate button, used
// when an administrator sets a password the user must change.
function tempPasswordField(name, label) {
  const f = field({ label, name, type: "text", required: true, minlength: state.minPw, autocomplete: "off",
    help: `At least ${state.minPw} characters. Give it to the user securely; they must change it at their first sign-in.` });
  const input = f.querySelector("input");
  const gen = h("button", { type: "button", class: "small", onclick: () => { input.value = randomPassword(); input.select(); } }, "Generate");
  input.after(h("div", { class: "toolbar" }, gen));
  return f;
}

function randomPassword() {
  const chars = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789";
  const bytes = crypto.getRandomValues(new Uint8Array(Math.max(16, state.minPw)));
  return Array.from(bytes, (b) => chars[b % chars.length]).join("");
}

// ---- setup, sign-in, forced password change ----

function setupView() {
  const form = h("form", null,
    formError(),
    field({ label: "Setup token", name: "token", required: true, autocomplete: "off", placeholder: "XXXX-XXXX-XXXX",
      help: "Printed in the server log when no administrator exists. Run: docker compose logs app" }),
    field({ label: "Instance name", name: "instance_name", required: true, value: "MailDaemon", maxlength: 60,
      help: "Shown in the header and on the sign-in page. You can change it later in System settings." }),
    h("div", { class: "grid-2" },
      field({ label: "Your name", name: "name", required: true, maxlength: 100, autocomplete: "name" }),
      field({ label: "Email", name: "email", type: "email", required: true, autocomplete: "username" })),
    h("div", { class: "grid-2" },
      field({ label: "Password", name: "password", type: "password", required: true, autocomplete: "new-password",
        minlength: state.minPw, help: `At least ${state.minPw} characters.` }),
      field({ label: "Confirm password", name: "confirm", type: "password", required: true, autocomplete: "new-password" })),
    h("button", { type: "submit", class: "primary block", "data-busy": "Setting up…" }, "Create administrator and sign in"));

  bindForm(form, async (v) => {
    if (!passwordsMatch(form, "password", "confirm")) return;
    await api("POST", "/setup", { token: v.token, instance_name: v.instance_name, name: v.name, email: v.email, password: v.password });
    await loadSession();
    toast("Setup complete. You are signed in as the platform administrator.");
    navigate("/", true);
  });

  return authLayout([
    h("h1", null, "Set up MailDaemon"),
    h("p", { class: "lead" }, "Create the platform administrator. This account manages organizations and system settings; it does not belong to any organization."),
    form,
  ], true);
}

function loginView() {
  const body = h("div");
  const signedIn = async () => {
    await loadSession();
    const next = sessionStorage.getItem("after-login") || "/";
    sessionStorage.removeItem("after-login");
    navigate(next, true);
  };

  function passwordStep() {
    const form = h("form", null,
      formError(),
      field({ label: "Email", name: "email", type: "email", required: true, autocomplete: "username webauthn" }),
      field({ label: "Password", name: "password", type: "password", required: true, autocomplete: "current-password" }),
      h("button", { type: "submit", class: "primary block", "data-busy": "Signing in…" }, "Sign in"));
    bindForm(form, async (v) => {
      const r = await api("POST", "/auth/login", v);
      if (r.mfa_required) {
        body.replaceChildren(h("h1", null, "Two-factor authentication"),
          mfaLoginStep({ token: r.mfa_token, methods: r.methods, onSignedIn: signedIn, onCancel: passwordStep }));
        return;
      }
      await signedIn();
    });
    const result = h("p", { class: "result bad", role: "alert" });
    const passkey = window.PublicKeyCredential && window.isSecureContext
      ? h("div", { class: "or" }, h("span", null, "or"),
        h("button", { type: "button", class: "block", onclick: async (e) => {
          e.target.disabled = true;
          result.textContent = "";
          try { await passkeySignIn(); await signedIn(); }
          catch (err) { result.textContent = err.message; }
          finally { e.target.disabled = false; }
        } }, "Sign in with a passkey"), result)
      : null;
    const sso = state.boot.sso
      ? h("div", { class: "or" }, passkey ? null : h("span", null, "or"),
        h("button", { type: "button", class: "block", onclick: () => ssoStep(form.elements.email.value) }, "Sign in with single sign-on"))
      : null;
    body.replaceChildren(...[h("h1", null, "Sign in"), h("p", { class: "lead" }, `Sign in to ${state.boot.instance_name}.`),
      ssoNotice(), form, passkey, sso].filter(Boolean));
  }

  // ssoStep asks for the email address, then hands over to the
  // organization's identity provider.
  function ssoStep(email) {
    const form = h("form", null,
      formError(),
      field({ label: "Work email", name: "email", type: "email", required: true, value: email, autocomplete: "username",
        help: "You are sent to your organization's sign-in page." }),
      h("button", { type: "submit", class: "primary block", "data-busy": "Opening your sign-in page…" }, "Continue"),
      h("div", { class: "or" }, h("button", { type: "button", class: "block ghost", onclick: passwordStep }, "Sign in with a password instead")));
    bindForm(form, async (v) => {
      const r = await api("POST", "/auth/oidc/start", { email: v.email });
      location.assign(r.redirect_url);
      await new Promise(() => {}); // keep the button busy while the page changes
    });
    body.replaceChildren(h("h1", null, "Single sign-on"), h("p", { class: "lead" }, "Sign in with your organization's account."), form);
    setTimeout(() => form.elements.email.focus(), 0);
  }
  passwordStep();
  return authLayout(body);
}

// The sign-in page shows why a single sign-on failed. Only known codes are
// shown, never text from the address bar.
const SSO_ERRORS = {
  expired: "The single sign-on took too long or was started in another browser. Try again.",
  denied: "The sign-in was cancelled at your organization's sign-in page.",
  unverified: "Your organization's sign-in did not confirm your email address. Ask your administrator.",
  no_email: "Your organization's sign-in sent no email address. Ask your administrator.",
  no_account: "There is no account for you here yet, or it is linked to another sign-in. Ask your administrator.",
  disabled: "This account is disabled. Contact your administrator.",
  failed: "Single sign-on failed. Try again, or ask your administrator to check the activity log.",
};

function ssoNotice() {
  const code = new URLSearchParams(location.search).get("sso_error");
  if (!code) return null;
  history.replaceState(null, "", "/login");
  return h("div", { class: "form-error", role: "alert" }, SSO_ERRORS[code] || SSO_ERRORS.failed);
}

function passwordForm({ submitLabel, onDone }) {
  const form = h("form", null,
    formError(),
    field({ label: "Current password", name: "current_password", type: "password", required: true, autocomplete: "current-password" }),
    field({ label: "New password", name: "new_password", type: "password", required: true, autocomplete: "new-password",
      minlength: state.minPw, help: `At least ${state.minPw} characters.` }),
    field({ label: "Confirm new password", name: "confirm", type: "password", required: true, autocomplete: "new-password" }),
    h("div", { class: "form-actions start" }, h("button", { type: "submit", class: "primary" }, submitLabel)));
  return bindForm(form, async (v) => {
    if (!passwordsMatch(form, "new_password", "confirm")) return;
    await api("POST", "/me/password", { current_password: v.current_password, new_password: v.new_password });
    form.reset();
    await onDone();
  });
}

function forcedPasswordView() {
  return authLayout([
    h("h1", null, "Choose a new password"),
    h("p", { class: "lead" }, "Your administrator set a temporary password. Choose your own to continue."),
    passwordForm({
      submitLabel: "Save password and continue",
      onDone: async () => {
        state.me.must_change_password = false;
        toast("Password changed.");
        navigate("/", true);
      },
    }),
    h("div", { class: "form-actions start" }, h("button", { type: "button", class: "ghost", onclick: signOut }, "Sign out")),
  ]);
}

function forcedMFAView() {
  const escape = state.platform && state.context
    ? h("button", { type: "button", class: "ghost", onclick: () => switchContext("").catch((err) => toast(err.message, "bad")) },
      "Switch to system administration")
    : null;
  return authLayout([
    h("h1", null, "Set up two-factor authentication"),
    h("p", { class: "lead" }, state.platform && state.context
      ? `${state.me.tenant_name} requires two-factor authentication. Add an authenticator app or a passkey to continue.`
      : "Your administrator requires two-factor authentication. Add an authenticator app or a passkey to continue."),
    securityCard((s) => {
      if (s.has) {
        state.mfaRequired = false;
        toast("Two-factor authentication is on.");
        navigate("/", true);
      }
    }),
    h("div", { class: "form-actions start" }, escape, h("button", { type: "button", class: "ghost", onclick: signOut }, "Sign out")),
  ], true);
}

// ---- tables ----

// table renders rows; columns: [{label, cell(row) -> node|string, className}].
function table(columns, rows, emptyText) {
  if (!rows.length) return h("div", { class: "card empty" }, h("p", null, emptyText));
  return h("div", { class: "table-wrap" }, h("table", null,
    h("thead", null, h("tr", null, columns.map((c) => h("th", { scope: "col" }, c.label)))),
    h("tbody", null, rows.map((row) => h("tr", null, columns.map((c) =>
      h("td", { class: c.className, "data-label": c.label && !c.className ? c.label : null }, c.cell(row))))))));
}

const badge = (text, kind = "") => h("span", { class: "badge " + kind }, text);

// ---- account ----

// pushCard lists the phones that get notifications from the app, with a
// test and removal.
function pushCard() {
  const card = h("section", { class: "card", id: "phones" }, h("h2", null, icon("cellphone", { size: 22 }), "Phone notifications"),
    h("p", { class: "muted" }, "Loading…"));
  const load = async () => {
    const st = await api("GET", "/me/push");
    const list = st.devices.length ? h("ul", { class: "device-list" }, st.devices.map((d) => {
      const result = h("span", { class: "small" });
      const test = h("button", { type: "button", class: "small", onclick: async () => {
        test.disabled = true;
        result.className = "small muted";
        result.textContent = "Sending…";
        try {
          await api("POST", `/me/push/devices/${d.id}/test`);
          result.className = "small ok-text";
          result.textContent = "Sent. Check the phone.";
        } catch (err) {
          result.className = "small bad-text";
          result.textContent = err.message;
          if (err.status === 502) setTimeout(() => load().catch(() => {}), 1500);
        } finally {
          test.disabled = false;
        }
      } }, "Send a test");
      const remove = h("button", { type: "button", class: "small danger", onclick: () => confirmAction({
        title: `Stop notifications to ${d.name}?`, message: "The phone no longer gets notifications until the app registers again.",
        confirmLabel: "Remove",
        action: async () => { await api("DELETE", `/me/push/devices/${d.id}`); toast(`${d.name} removed.`); await load(); },
      }) }, "Remove");
      let gateway = "";
      try { gateway = new URL(d.endpoint).host; } catch { /* shown without */ }
      return h("li", { class: "device" },
        icon("cellphone", { size: 28, cls: "muted" }),
        h("div", { class: "grow" },
          h("div", { class: "cell-main" }, d.name, d.only_important ? badge("Important mail only") : null),
          h("div", { class: "cell-sub" }, [`Through ${gateway}`, d.last_sent_at ? `last notified ${fmtAgo(d.last_sent_at)}` : "not notified yet"].join(" · ")),
          d.topic_note ? h("div", { class: "small " + (d.topic_status === "failed" ? "bad-text" : "muted") }, d.topic_note) : null,
          d.last_error ? h("div", { class: "small bad-text" }, d.last_error) : null,
          result),
        h("div", { class: "toolbar" }, test, remove));
    })) : h("p", null, st.available
      ? "No phone yet. Install the MailDaemon app on your Android phone, sign in, and turn on notifications there."
      : st.reason);
    card.replaceChildren(card.firstChild,
      h("p", { class: "muted" }, "New mail in your inboxes is sent to the MailDaemon app on your phones through UnifiedPush (for example with ntfy), encrypted end to end."),
      list,
      st.available ? h("p", { class: "muted small" }, `Gateways allowed by your organization: ${st.gateways.join(", ")}.`) : null);
  };
  load().catch((err) => card.append(h("p", { class: "result bad" }, err.message)));
  return card;
}

// mcpCard lists the AI clients connected to the user's mail through the
// MCP server, and creates personal access tokens.
function mcpCard() {
  const card = h("section", { class: "card", id: "ai-clients" }, h("h2", null, icon("creation", { size: 22 }), "AI clients (MCP)"),
    h("p", { class: "muted" }, "Loading…"));
  const copy = (text, what) => navigator.clipboard?.writeText(text).then(() => toast(`${what} copied.`));
  const load = async () => {
    const st = await api("GET", "/me/mcp");
    const url = h("code", { class: "redirect-url" }, st.url);
    const intro = h("p", { class: "muted" }, "Connect an AI client such as Claude or Home Assistant to search and read your mail. " +
      "It reads within your AI settings above. It can change mail (mark read, tag, move, save drafts) only if you allow that in the AI settings, and it can never delete or send. " +
      "Your mail is then processed by that client's AI service.");
    if (!st.available) {
      card.replaceChildren(card.firstChild, intro, h("p", null, st.reason));
      return;
    }
    const list = st.grants.length ? table([
      { label: "Client", cell: (g) => h("div", null, h("div", { class: "cell-main" }, g.name),
          h("div", { class: "cell-sub" }, g.kind === "oauth" ? `Signed in with OAuth${g.redirect_uri ? ` · ${hostOf(g.redirect_uri)}` : ""}` : "Access token")) },
      { label: "Created", cell: (g) => fmtDate(g.created_at) },
      { label: "Last used", cell: (g) => g.last_used_at ? h("div", null, fmtAgo(g.last_used_at), h("div", { class: "cell-sub" }, g.last_ip)) : "never" },
      { label: "Expires", cell: (g) => g.kind === "oauth" ? `${fmtDate(g.expires_at)} unless used` : fmtDate(g.expires_at) },
      { label: "", className: "actions", cell: (g) => h("button", { class: "small danger", onclick: () => confirmAction({
          title: `Disconnect ${g.name}?`, message: "The client can no longer read your mail. It must be connected again to use it.",
          confirmLabel: "Disconnect",
          action: async () => { await api("DELETE", `/me/mcp/grants/${g.id}`); toast(`${g.name} disconnected.`); await load(); },
        }) }, "Disconnect") },
    ], st.grants, "") : h("p", null, "No AI client is connected.");
    const create = h("button", { type: "button", onclick: () => tokenDialog(st.url, load) }, "Create an access token");
    card.replaceChildren(card.firstChild, intro,
      h("p", null, "Server address: ", url, " ", iconButton("content-copy", "Copy the server address", () => copy(st.url, "Address"), { cls: "small" })),
      h("p", { class: "muted small" }, "Clients that support OAuth (such as Claude) need only this address: they open a page here where you approve them. " +
        "For other clients, create an access token and send it as Authorization: Bearer <token>."),
      list, h("div", { class: "form-actions start mt" }, create));
  };
  const hostOf = (u) => { try { return new URL(u).host || u; } catch { return u; } };
  load().catch((err) => card.append(h("p", { class: "result bad" }, err.message)));
  return card;
}

function tokenDialog(url, done) {
  openDialog("Create an access token", (close) => {
    const form = h("form", null, formError(),
      field({ label: "Name", name: "name", required: true, maxlength: 100, placeholder: "Home Assistant", help: "So you recognize it later." }),
      field({ label: "Valid for", name: "days", type: "select", value: "90", options: [["30", "30 days"], ["90", "90 days"], ["365", "One year"]] }),
      h("div", { class: "form-actions" }, h("button", { type: "button", onclick: close }, "Cancel"),
        h("button", { type: "submit", class: "primary", "data-busy": "Creating…" }, "Create")));
    bindForm(form, async (v) => {
      const r = await api("POST", "/me/mcp/tokens", { name: v.name, days: Number(v.days) });
      const token = h("code", { class: "redirect-url" }, r.token);
      const example = JSON.stringify({ mcpServers: { maildaemon: { type: "http", url, headers: { Authorization: `Bearer ${r.token}` } } } }, null, 2);
      form.replaceWith(h("div", null,
        h("p", null, "Copy the token now: it is not shown again. Anyone with it can read your mail until it expires or you disconnect it."),
        h("p", null, token, " ", iconButton("content-copy", "Copy the token", () =>
          navigator.clipboard?.writeText(r.token).then(() => toast("Token copied.")), { cls: "small" })),
        h("p", { class: "muted small" }, "For example, in a client configured with JSON:"),
        h("pre", { class: "code-block" }, example),
        h("div", { class: "form-actions" }, h("button", { type: "button", class: "primary", onclick: close }, "Done"))));
      done().catch(() => {});
    });
    return form;
  });
}

// consentView asks the user to allow an AI client (OAuth) to read their mail.
function consentView() {
  const request = new URLSearchParams(location.search).get("request") || "";
  const body = h("div", null, h("p", { class: "muted" }, "Loading…"));
  const go = (redirect) => { location.assign(redirect); };
  const decide = async (allow, btn) => {
    btn.disabled = true;
    try {
      const r = await api("POST", "/oauth/consent", { request, allow });
      body.replaceChildren(h("p", null, allow ? "Allowed. Returning to the AI client…" : "Cancelled. Returning to the AI client…"));
      go(r.redirect);
    } catch (err) {
      btn.disabled = false;
      body.append(h("p", { class: "result bad" }, err.message));
    }
  };
  api("GET", `/oauth/consent?request=${encodeURIComponent(request)}`).then((d) => {
    const allow = h("button", { type: "button", class: "primary", disabled: !d.available, onclick: () => decide(true, allow) }, "Allow");
    const deny = h("button", { type: "button", onclick: () => decide(false, deny) }, "Cancel");
    body.replaceChildren(...[
      h("p", null, h("strong", null, d.client_name), " wants to read your mail."),
      h("ul", null,
        h("li", null, `Signed in as ${d.user}${d.organization ? ` in ${d.organization}` : ""}.`),
        h("li", null, "It can search, count and read your messages, within your AI settings. It cannot change, delete or send anything."),
        h("li", null, "Your mail is then processed by that client's AI service."),
        h("li", null, "You can disconnect it at any time on your Account page.")),
      h("p", { class: "muted small" }, "After you answer, you go to ", h("code", null, d.redirect_host), ". The name above is given by the client itself: " +
        "allow only if you just asked an AI client you trust to connect to MailDaemon."),
      d.available ? null : h("p", { class: "result bad" }, d.reason),
      h("div", { class: "form-actions" }, deny, allow)].filter(Boolean));
  }).catch((err) => body.replaceChildren(h("p", { class: "result bad" }, err.message)));
  return authLayout([h("h1", null, "Connect an AI client"), body]);
}

async function accountView(main) {
  const me = state.me;
  main.append(pageHead("Account", "Your profile, password, two-factor authentication, appearance and signed-in devices."));

  const profile = h("form", null,
    formError(),
    h("div", { class: "grid-2" },
      field({ label: "Name", name: "name", required: true, value: me.name, maxlength: 100, autocomplete: "name" }),
      field({ label: "Email", name: "email_display", value: me.email, disabled: true,
        help: "Only an administrator can change an email address." })),
    h("p", { class: "muted small" }, state.platform
      ? `Role: Platform administrator${me.tenant_name ? `, working in ${me.tenant_name} as ${roleWord(me.role)}` : ""}`
      : `Role: ${ROLE_LABEL[me.role]}${me.tenant_name ? ` in ${me.tenant_name}` : ""}`),
    h("div", { class: "form-actions start" }, h("button", { type: "submit", class: "primary" }, "Save profile")));
  bindForm(profile, async (v) => {
    const r = await api("PATCH", "/me", { name: v.name });
    state.me.name = r.user.name;
    const nameEl = document.querySelector(".user-name");
    if (nameEl) nameEl.textContent = r.user.name;
    toast("Profile saved.");
  });

  const themeSelect = field({ label: "Theme", name: "theme", type: "select", value: getTheme(),
    options: [["system", "System (follow the device setting)"], ["light", "Light"], ["dark", "Dark"]],
    help: "Saved in this browser only." });
  themeSelect.querySelector("select").addEventListener("change", (e) => { setTheme(e.target.value); render(); });

  // The accent colour: twenty tones, shown as they are; theme.js adjusts them
  // where the text in that colour would not read.
  const accentName = h("strong", null, getAccent());
  const swatches = h("div", { class: "swatches", role: "group", "aria-label": "Accent colour" });
  const drawSwatches = () => {
    accentName.textContent = getAccent();
    swatches.replaceChildren(...accents().map(([name, tone]) => h("button", {
      type: "button", class: "swatch", title: name, "aria-label": name, "aria-pressed": String(getAccent() === name),
      style: { background: tone, color: onColor(tone) },
      onclick: () => { setAccent(name); drawSwatches(); },
    }, icon("check", { size: 22 }))));
  };
  drawSwatches();
  const accentPicker = h("div", { class: "field" },
    h("span", { class: "label" }, "Accent colour: ", accentName), swatches,
    h("span", { class: "help" }, "The Android app has its own accent colour."));

  const sessions = h("div", null, h("p", { class: "muted" }, "Loading…"));
  const ai = hasMail() ? h("section", { class: "card", id: "ai" }, h("h2", null, "AI"), h("p", { class: "muted" }, "Loading…")) : null;
  if (ai) aiSettingsCard().then((card) => ai.replaceWith(card)).catch((err) => ai.append(h("p", { class: "result bad" }, err.message)));
  const phones = hasMail() ? pushCard() : null;
  const mcp = hasMail() ? mcpCard() : null;

  main.append(
    h("section", { class: "card" }, h("h2", null, "Profile"), h("p", { class: "muted" }, "How you appear to others."), profile),
    h("section", { class: "card" }, h("h2", null, "Password"),
      h("p", { class: "muted" }, "Changing your password signs you out on all other devices."),
      passwordForm({ submitLabel: "Change password", onDone: async () => { toast("Password changed. Other devices were signed out."); await loadSessions(); } })),
    Object.assign(securityCard(), { id: "security" }),
    h("section", { class: "card" }, h("h2", null, "Appearance"), themeSelect, accentPicker),
    ai,
    phones,
    mcp,
    h("section", { class: "card", id: "sessions" }, h("h2", null, "Signed-in devices"),
      h("p", { class: "muted" }, "Sign out any device you do not recognize."), sessions));

  async function loadSessions() {
    const list = await api("GET", "/me/sessions");
    const others = list.filter((s) => !s.current);
    sessions.replaceChildren(
      table([
        { label: "Device", cell: (s) => h("div", null, h("div", { class: "cell-main" }, describeAgent(s.user_agent)),
            h("div", { class: "cell-sub" }, s.ip || "unknown address")) },
        { label: "Signed in", cell: (s) => fmtDateTime(s.created_at) },
        { label: "Last active", cell: (s) => [s.current ? badge("This device", "accent") : fmtAgo(s.last_seen_at),
          s.sso ? [" ", badge("Single sign-on")] : null] },
        { label: "", className: "actions", cell: (s) => s.current ? null :
            h("button", { class: "small danger", onclick: async () => {
              await api("DELETE", `/me/sessions/${s.id}`);
              toast("Device signed out.");
              await loadSessions();
            } }, "Sign out") },
      ], list, "No active sessions."),
      others.length ? h("div", { class: "form-actions start mt" },
        h("button", { class: "danger", onclick: async () => {
          await api("POST", "/me/sessions/revoke-others");
          toast("All other devices were signed out.");
          await loadSessions();
        } }, `Sign out all other devices (${others.length})`)) : "");
  }
  await loadSessions();
  if (location.hash) setTimeout(() => document.getElementById(location.hash.slice(1))?.scrollIntoView(), 300);
}

// ---- users (organization admins) ----

async function usersView(main) {
  let users = await api("GET", "/admin/users");
  const search = h("input", { type: "search", placeholder: "Filter by name or email", "aria-label": "Filter users" });
  const list = h("div");

  main.append(
    pageHead("Users", `People in ${state.me.tenant_name}. New users choose their own password at their first sign-in.`,
      h("button", { class: "primary", onclick: () => userDialog() }, "Add user")),
    h("div", { class: "toolbar mb" }, search),
    list);
  search.addEventListener("input", draw);

  function status(u) {
    if (u.platform_member) return badge("Platform administrator", "accent");
    if (u.disabled) return badge("Disabled", "bad");
    if (u.must_change_password) return badge("Must change password", "warn");
    return badge("Active", "ok");
  }

  function draw() {
    const q = search.value.trim().toLowerCase();
    const rows = users.filter((u) => !q || u.name.toLowerCase().includes(q) || u.email.toLowerCase().includes(q));
    list.replaceChildren(table([
      { label: "Name", cell: (u) => h("div", null,
          h("div", { class: "cell-main" }, u.name, u.id === state.me.id ? h("span", { class: "muted" }, " (you)") : null),
          h("div", { class: "cell-sub" }, u.email)) },
      { label: "Role", cell: (u) => ROLE_LABEL[u.role] },
      { label: "Status", cell: status },
      { label: "Two-factor", cell: (u) => u.totp_enabled || u.passkeys
          ? badge([u.totp_enabled && "App", u.passkeys && `${u.passkeys} passkey${u.passkeys > 1 ? "s" : ""}`].filter(Boolean).join(" + "), "ok")
          : badge("Off") },
      { label: "Added", cell: (u) => fmtDate(u.created_at) },
      { label: "", className: "actions", cell: (u) => u.platform_member
          ? h("span", { class: "muted small", title: "Platform administrators manage their own membership under Organizations." }, "Managed by the platform")
          : [
          h("button", { class: "small", onclick: () => userDialog(u) }, "Edit"),
          u.id === state.me.id ? null : h("button", { class: "small", onclick: () => resetDialog(u) }, "Reset password"),
          u.id === state.me.id || !(u.totp_enabled || u.passkeys) ? null
            : h("button", { class: "small", onclick: () => resetMFA(u) }, "Reset two-factor"),
          u.id === state.me.id ? null : h("button", { class: "small danger", onclick: () => deleteUser(u) }, "Delete"),
        ] },
    ], rows, q ? "No users match the filter." : "No users yet."));
  }

  const roleOptions = [["user", "Member: uses mail"], ["tenant_admin", "Administrator: also manages users and settings"]];

  function userDialog(u) {
    const isNew = !u;
    const self = u && u.id === state.me.id;
    openDialog(isNew ? "Add user" : `Edit ${u.name}`, (close) => {
      const form = h("form", null,
        formError(),
        field({ label: "Name", name: "name", required: true, value: u?.name, maxlength: 100 }),
        isNew ? field({ label: "Email", name: "email", type: "email", required: true,
          help: "Used to sign in. It cannot be changed later." }) : null,
        field({ label: "Role", name: "role", type: "select", value: u?.role || "user", options: roleOptions, disabled: self,
          help: self ? "You cannot change your own role." : null }),
        isNew ? tempPasswordField("password", "Temporary password") : null,
        !isNew && !self ? field({ label: "Disable sign-in", name: "disabled", type: "checkbox", value: u.disabled,
          help: "Signs the user out everywhere and blocks new sign-ins. Their data is kept." }) : null,
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary" }, isNew ? "Add user" : "Save changes")));
      return bindForm(form, async (v) => {
        if (isNew) {
          const created = await api("POST", "/admin/users", v);
          users.push(created);
          toast(`${created.name} was added. Share the temporary password with them.`);
        } else {
          const updated = await api("PATCH", `/admin/users/${u.id}`,
            { name: v.name, role: v.role ?? u.role, disabled: v.disabled ?? u.disabled });
          users = users.map((x) => (x.id === u.id ? updated : x));
          if (self) { state.me.name = updated.name; const n = document.querySelector(".user-name"); if (n) n.textContent = updated.name; }
          toast("Changes saved.");
        }
        users.sort((a, b) => a.name.localeCompare(b.name));
        draw();
        close();
      });
    });
  }

  function resetDialog(u) {
    openDialog(`Reset password for ${u.name}`, (close) => {
      const form = h("form", null,
        h("p", null, `${u.name} will be signed out everywhere and must choose a new password at their next sign-in.`),
        formError(),
        tempPasswordField("password", "Temporary password"),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary" }, "Reset password")));
      return bindForm(form, async (v) => {
        await api("POST", `/admin/users/${u.id}/password`, v);
        users = users.map((x) => (x.id === u.id ? { ...x, must_change_password: true } : x));
        draw();
        toast("Password reset. Share the temporary password with the user.");
        close();
      });
    });
  }

  function resetMFA(u) {
    confirmAction({
      title: `Reset two-factor authentication for ${u.name}?`,
      message: `Removes ${u.name}'s authenticator app, passkeys and recovery codes, for example after a lost phone. They can then sign in with their password alone and set up two-factor authentication again.`,
      confirmLabel: "Reset two-factor",
      action: async () => {
        await api("POST", `/admin/users/${u.id}/mfa-reset`);
        users = users.map((x) => (x.id === u.id ? { ...x, totp_enabled: false, passkeys: 0, recovery_codes_left: 0 } : x));
        draw();
        toast(`Two-factor authentication was reset for ${u.name}.`);
      },
    });
  }

  function deleteUser(u) {
    confirmAction({
      title: `Delete ${u.name}?`,
      message: `${u.email} will lose access immediately and the account is removed permanently.`,
      confirmLabel: "Delete user",
      action: async () => {
        await api("DELETE", `/admin/users/${u.id}`);
        users = users.filter((x) => x.id !== u.id);
        draw();
        toast(`${u.name} was deleted.`);
      },
    });
  }

  draw();
}

// ---- organizations (platform admins) ----

async function organizationsView(main) {
  let tenants = await api("GET", "/platform/tenants");
  const list = h("div");
  main.append(
    pageHead("Organizations", "Each organization has its own users and settings. Data is never shared between organizations. Join one to have your own mailboxes there.",
      h("button", { class: "primary", onclick: () => createDialog() }, "Add organization")),
    list);

  const membership = (t) => state.memberships.find((m) => m.tenant_id === t.id);
  const refresh = async () => { await loadSession(); tenants = await api("GET", "/platform/tenants"); render(); };

  function draw() {
    list.replaceChildren(table([
      { label: "Name", cell: (t) => h("span", { class: "cell-main" }, t.name) },
      { label: "Users", cell: (t) => String(t.users) },
      { label: "Status", cell: (t) => t.disabled ? badge("Disabled", "bad") : badge("Active", "ok") },
      { label: "You", cell: (t) => { const m = membership(t); return m ? badge(m.role === "tenant_admin" ? "Administrator" : "Member", "accent") : h("span", { class: "muted" }, "Not a member"); } },
      { label: "Created", cell: (t) => fmtDate(t.created_at) },
      { label: "", className: "actions", cell: (t) => {
          const m = membership(t);
          return [
            m && !t.disabled ? h("button", { class: "small primary", onclick: () => switchContext(t.id).catch((err) => toast(err.message, "bad")) }, "Open") : null,
            h("button", { class: "small", onclick: () => joinDialog(t, m) }, m ? "Change role" : "Join"),
            m ? h("button", { class: "small", onclick: () => leaveTenant(t) }, "Leave") : null,
            h("button", { class: "small", onclick: () => editDialog(t) }, "Edit"),
            h("button", { class: "small danger", onclick: () => deleteTenant(t) }, "Delete"),
          ];
        } },
    ], tenants, "No organizations yet. Add one to create its first administrator."));
  }

  const joinOptions = [["user", "Member: my own mailboxes"], ["tenant_admin", "Administrator: my own mailboxes, and I also manage its users and settings"]];

  function joinDialog(t, m) {
    openDialog(m ? `Your role in ${t.name}` : `Join ${t.name}`, (close) => {
      const form = h("form", null,
        h("p", null, "You keep your platform administrator account and sign-in. Its other users see you in their user list but cannot change your account; your mail there stays private to you."),
        formError(),
        field({ label: "Join as", name: "role", type: "select", value: m?.role || "user", options: joinOptions }),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary" }, m ? "Save role" : "Join")));
      return bindForm(form, async (v) => {
        await api("PUT", `/platform/tenants/${t.id}/membership`, v);
        close();
        toast(m ? "Role changed." : `You joined ${t.name}. Choose it in "Working in" at the top to use its mail.`);
        await refresh();
      });
    });
  }

  function leaveTenant(t) {
    confirmAction({
      title: `Leave ${t.name}?`,
      message: `Your mail accounts in ${t.name} and all of their downloaded mail are deleted from MailDaemon. Mail on the mail servers is not touched.`,
      confirmLabel: "Leave and delete my mail there",
      requireText: t.name,
      action: async () => {
        await api("DELETE", `/platform/tenants/${t.id}/membership`);
        toast(`You left ${t.name}.`);
        await refresh();
      },
    });
  }

  function createDialog() {
    openDialog("Add organization", (close) => {
      const form = h("form", null,
        formError(),
        field({ label: "Organization name", name: "name", required: true, maxlength: 100 }),
        field({ label: "Join it yourself", name: "join_as", type: "select", value: "",
          options: [["", "No"], ["user", "Yes, as a member"], ["tenant_admin", "Yes, as an administrator"]],
          help: "Gives you your own mailboxes in this organization. As an administrator you can also leave the fields below empty." }),
        h("h3", { class: "subhead" }, "First administrator"),
        h("p", { class: "muted small mb" }, "This person manages the organization's users and settings."),
        field({ label: "Name", name: "admin_name", required: true, maxlength: 100 }),
        field({ label: "Email", name: "admin_email", type: "email", required: true }),
        tempPasswordField("admin_password", "Temporary password"),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary" }, "Add organization")));
      const adminFields = ["admin_name", "admin_email", "admin_password"].map((n) => form.elements[n]);
      form.elements.join_as.addEventListener("change", (e) => {
        const optional = e.target.value === "tenant_admin";
        adminFields.forEach((el) => (el.required = !optional));
        form.querySelector(".subhead").textContent = optional ? "Another administrator (optional)" : "First administrator";
      });
      return bindForm(form, async (v) => {
        const t = await api("POST", "/platform/tenants", v);
        tenants.push(t);
        tenants.sort((a, b) => a.name.localeCompare(b.name));
        close();
        toast(v.admin_email ? `${t.name} was added. Share the temporary password with its administrator.` : `${t.name} was added.`);
        if (v.join_as) await refresh(); else draw();
      });
    });
  }

  function editDialog(t) {
    openDialog(`Edit ${t.name}`, (close) => {
      const form = h("form", null,
        formError(),
        field({ label: "Organization name", name: "name", required: true, value: t.name, maxlength: 100 }),
        field({ label: "Disable organization", name: "disabled", type: "checkbox", value: t.disabled,
          help: "Blocks sign-in for all of its users. Their data is kept." }),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary" }, "Save changes")));
      return bindForm(form, async (v) => {
        const updated = await api("PATCH", `/platform/tenants/${t.id}`, v);
        tenants = tenants.map((x) => (x.id === t.id ? { ...updated, users: t.users } : x));
        draw();
        toast("Changes saved.");
        close();
      });
    });
  }

  function deleteTenant(t) {
    confirmAction({
      title: `Delete ${t.name}?`,
      message: `This permanently deletes the organization, its ${t.users} user(s), their settings and activity log. It cannot be undone.`,
      confirmLabel: "Delete organization",
      requireText: t.name,
      action: async () => {
        await api("DELETE", `/platform/tenants/${t.id}`);
        tenants = tenants.filter((x) => x.id !== t.id);
        draw();
        toast(`${t.name} was deleted.`);
      },
    });
  }

  draw();
}

// ---- settings (generated from the server's registry) ----

async function settingsForm(main, path, { onSaved } = {}) {
  let { defs, values } = await api("GET", path);
  const form = h("form");
  const groups = [...new Set(defs.map((d) => d.group))];

  function control(d) {
    const v = values[d.key];
    const range = d.type === "int" ? ` Allowed: ${d.min} to ${d.max}.` : "";
    switch (d.type) {
      case "bool":
        return field({ label: d.label, name: d.key, type: "checkbox", value: v, help: d.help });
      case "int":
        return field({ label: d.label, name: d.key, type: "number", value: v, min: d.min, max: d.max, required: true, help: d.help + range });
      case "text":
        return field({ label: d.label, name: d.key, type: "textarea", value: v, rows: 5, maxlength: d.max || null,
          help: d.help + (d.max ? ` At most ${d.max.toLocaleString()} characters.` : "") });
      case "choice":
        return field({ label: d.label, name: d.key, type: "select", value: v, help: d.help,
          options: d.options.map((o) => [o.value, o.label]) });
      case "secret": {
        const f = field({ label: d.label, name: d.key, type: "password", autocomplete: "new-password",
          placeholder: v ? "Stored. Type a new value to replace it." : "Not set", help: d.help });
        f.querySelector("label").append(" ", v ? badge("Stored", "ok") : badge("Not set"));
        if (v) f.append(field({ label: "Remove the stored value", name: d.key + "__remove", type: "checkbox", value: false }));
        return f;
      }
      default:
        return field({ label: d.label, name: d.key, type: d.type === "url" ? "url" : "text", value: v,
          maxlength: d.max || null, required: d.min > 0, help: d.help });
    }
  }

  form.append(formError(), ...groups.map((g) => {
    const card = h("section", { class: "card settings-group" }, h("h2", null, g),
      defs.filter((d) => d.group === g).map(control));
    if (defs.some((d) => d.key === "ai.localai_url") && g === "AI") card.append(localAITest(form));
    if (defs.some((d) => d.key === "oidc.issuer") && g === "Single sign-on (OIDC)") card.append(oidcPanel(form));
    return card;
  }), h("div", { class: "form-actions start mt" }, h("button", { type: "submit", class: "primary" }, "Save settings")));

  bindForm(form, async (v) => {
    const changes = {};
    for (const d of defs) {
      if (d.type === "secret") {
        if (v[d.key]) changes[d.key] = v[d.key];
        else if (v[d.key + "__remove"]) changes[d.key] = null;
      } else if (v[d.key] !== undefined && JSON.stringify(v[d.key]) !== JSON.stringify(values[d.key])) {
        changes[d.key] = v[d.key];
      }
    }
    if (!Object.keys(changes).length) { toast("Nothing changed."); return; }
    ({ defs, values } = await api("PUT", path, changes));
    toast("Settings saved.");
    if (onSaved) onSaved(values);
    main.replaceChildren(main.firstChild);
    await settingsForm(main, path, { onSaved });
  });
  main.append(form);
}

// oidcPanel shows the redirect URL to register at the identity provider
// and checks the provider's issuer.
function oidcPanel(form) {
  const redirect = h("code", { class: "redirect-url" }, "…");
  const result = h("p", { class: "result", role: "status" });
  const copy = iconButton("content-copy", "Copy the redirect URL", () =>
    navigator.clipboard?.writeText(redirect.textContent).then(() => toast("Redirect URL copied.")), { cls: "small" });
  api("GET", "/admin/oidc").then((r) => {
    redirect.textContent = r.redirect_url;
    if (!r.allowed) { result.className = "result bad"; result.textContent = "The platform administrator does not allow organizations to use single sign-on."; }
  }).catch((err) => { result.textContent = err.message; });
  const btn = h("button", { type: "button", onclick: async () => {
    btn.disabled = true;
    result.className = "result muted";
    result.textContent = "Checking the provider…";
    try {
      const r = await api("POST", "/admin/oidc/test", { issuer: form.elements["oidc.issuer"].value });
      result.className = "result " + (r.ok ? "ok" : "bad");
      result.textContent = r.detail;
    } catch (err) {
      result.className = "result bad";
      result.textContent = err.message;
    } finally {
      btn.disabled = false;
    }
  } }, "Check provider");
  return h("div", { class: "oidc-panel" },
    h("p", { class: "small" }, "Redirect URL to register at the provider:"),
    h("div", { class: "toolbar" }, redirect, copy),
    h("p", { class: "muted small" }, "Scopes: openid, email and profile. Sign-in uses the authorization code flow with PKCE. If MailDaemon runs behind a reverse proxy, set Public address in the system settings first, so this URL is right."),
    h("div", { class: "toolbar mt" }, btn), result);
}

function localAITest(form) {
  const result = h("p", { class: "result", role: "status" });
  const embedResult = h("p", { class: "result", role: "status" });
  const indexStatus = h("p", { class: "muted small", role: "status" });
  const models = h("datalist", { id: "ai-models" });
  const el = (n) => form.elements[n];
  const run = async (quiet) => {
    const url = el("ai.localai_url").value;
    if (!url) { if (!quiet) { result.className = "result bad"; result.textContent = "Enter the LocalAI URL first."; } return; }
    btn.disabled = true;
    result.className = "result muted";
    result.textContent = quiet ? "Loading the server's models…" : "Testing…";
    embedResult.textContent = "";
    try {
      const r = await api("POST", "/platform/settings/test-localai", {
        url, api_key: el("ai.localai_api_key").value || undefined,
        embedding_model: quiet ? "" : el("ai.embedding_model").value,
        embedding_dimensions: Number(el("ai.embedding_dimensions").value) || 0,
      });
      result.className = "result " + (r.ok ? "ok" : "bad");
      result.textContent = r.detail + (r.models.length ? " Choose the models from the suggestions in the fields above." : "");
      models.replaceChildren(...r.models.map((m) => h("option", { value: m })));
      if (r.embedding_detail) {
        embedResult.className = "result " + (r.embedding_ok ? "ok" : "bad");
        embedResult.replaceChildren(r.embedding_detail);
        if (r.embedding_dims) {
          embedResult.append(" ", h("button", { type: "button", class: "small", onclick: () => {
            el("ai.embedding_dimensions").value = r.embedding_dims;
            embedResult.className = "result muted";
            embedResult.textContent = `Set to ${r.embedding_dims}. Save settings to apply.`;
          } }, `Use ${r.embedding_dims}`));
        }
      }
    } catch (err) {
      result.className = "result bad";
      result.textContent = err.message;
    } finally {
      btn.disabled = false;
    }
  };
  const btn = h("button", { type: "button", onclick: () => run(false) }, "Test connection");

  const fmt = (n) => n.toLocaleString();
  const refreshIndex = async () => {
    if (!indexStatus.isConnected) return;
    try {
      const s = await api("GET", "/platform/ai/index");
      let text;
      if (!s.vectors_available) text = "Semantic search is off: the database has no pgvector extension. Run the database with the pgvector/pgvector image.";
      else if (!s.model) text = "Semantic search is off. Enter an embedding model to turn it on; until then Ask AI finds messages by keywords.";
      else if (s.total === 0) text = `Semantic search index (${s.model}, ${s.dims} dimensions): no mail yet in organizations that allow AI.`;
      else text = `Semantic search index (${s.model}, ${s.dims} dimensions, ${fmt(s.max_chars)} characters per message): ` +
        `${fmt(s.embedded)} of ${fmt(s.total)} messages indexed` +
        (s.embedded + s.failed < s.total ? ", continuing in the background." : ".");
      indexStatus.replaceChildren(text,
        s.failed ? h("span", { class: "warn-text" }, ` ${fmt(s.failed)} message(s) skipped because the embedding server rejected them even when shortened` +
          (s.last_failure ? `: ${s.last_failure}` : "") + ". They are retried if you change the embedding settings.") : "",
        s.error ? h("span", { class: "bad-text" }, ` Last error: ${s.error}`) : "");
    } catch { /* shown next time */ }
    setTimeout(refreshIndex, 10000);
  };

  setTimeout(() => {
    for (const name of ["ai.chat_model", "ai.embedding_model"]) {
      const input = el(name);
      if (input) {
        input.setAttribute("list", "ai-models");
        input.setAttribute("placeholder", "Press Test connection to list models");
      }
    }
    if (el("ai.localai_url").value) run(true);
    refreshIndex();
  }, 0);
  return h("div", null, models, h("div", { class: "toolbar" }, btn,
    h("span", { class: "muted small" }, "Checks the server and, if set, the embedding model, with the values in this form, saved or not.")),
    result, embedResult, indexStatus);
}

async function systemSettingsView(main) {
  main.append(pageHead("System settings", "Apply to the whole instance and every organization."));
  await settingsForm(main, "/platform/settings", {
    onSaved: (v) => {
      state.boot.instance_name = v["instance.name"];
      document.querySelector(".brand").lastChild.textContent = v["instance.name"];
      setTitle("System settings");
    },
  });
}

async function tenantSettingsView(main) {
  main.append(pageHead("Settings", `Apply to ${state.me.tenant_name} only.`));
  await settingsForm(main, "/admin/settings");
}

// ---- activity log ----

const ACTION_LABEL = {
  "setup.completed": "Completed setup",
  "auth.login": "Signed in",
  "auth.login_failed": "Failed sign-in",
  "auth.sso_failed": "Failed single sign-on",
  "push.device_added": "Added a phone for notifications",
  "mcp.token_created": "Created an access token for an AI client",
  "mcp.oauth_granted": "Allowed an AI client to read mail",
  "mcp.oauth_revoked": "Revoked an AI client",
  "mcp.grant_revoked": "Disconnected an AI client",
  "mcp.write_allowed": "Let AI clients (MCP) change mail",
  "mcp.write_refused": "Stopped AI clients (MCP) from changing mail",
  "push.device_removed": "Removed a phone for notifications",
  "user.sso_linked": "Linked a single sign-on account",
  "auth.mfa_failed": "Failed two-factor check",
  "user.mfa_added": "Turned on two-factor",
  "user.mfa_removed": "Removed a two-factor method",
  "user.mfa_reset": "Reset someone's two-factor",
  "user.recovery_codes": "Created new recovery codes",
  "membership.joined": "Platform administrator joined",
  "membership.left": "Platform administrator left",
  "user.created": "Added user",
  "user.updated": "Changed user",
  "user.deleted": "Deleted user",
  "user.password_reset": "Reset a password",
  "user.password_changed": "Changed own password",
  "settings.updated": "Changed settings",
  "tenant.created": "Added organization",
  "tenant.updated": "Changed organization",
  "tenant.deleted": "Deleted organization",
};

async function activityView(main, platform) {
  const path = platform ? "/platform/audit" : "/admin/audit";
  let entries = await api("GET", path);
  main.append(pageHead(platform ? "System activity" : "Activity",
    platform ? "Sign-ins and changes across the instance, newest first."
      : `Sign-ins and changes in ${state.me.tenant_name}, newest first.`));
  const list = h("div");
  const more = h("div", { class: "form-actions start mt" });
  main.append(list, more);

  function draw(hasMore) {
    list.replaceChildren(table([
      { label: "When", cell: (e) => fmtDateTime(e.at) },
      platform ? { label: "Organization", cell: (e) => e.tenant_name || h("span", { class: "muted" }, "Platform") } : null,
      { label: "Who", cell: (e) => e.actor_email || h("span", { class: "muted" }, "Unknown") },
      { label: "What", cell: (e) => ACTION_LABEL[e.action] || e.action },
      { label: "Details", cell: (e) => e.detail || h("span", { class: "muted" }, "None") },
      { label: "IP address", cell: (e) => e.ip },
    ].filter(Boolean), entries, "No activity recorded yet."));
    more.replaceChildren(hasMore ? h("button", { onclick: loadMore }, "Load older entries") : "");
  }

  async function loadMore() {
    const older = await api("GET", `${path}?before=${entries[entries.length - 1].id}`);
    entries = entries.concat(older);
    draw(older.length === 50);
  }

  draw(entries.length === 50);
}

// ---- start ----

async function start() {
  setAuthErrorHandler(onAuthError);
  document.addEventListener("click", onLinkClick);
  window.addEventListener("popstate", render);
  try {
    await loadSession();
  } catch (err) {
    mount(h("div", { class: "auth" }, h("div", { class: "card" },
      h("h1", null, "Cannot reach MailDaemon"), h("p", { class: "muted" }, err.message),
      h("br"), h("button", { onclick: () => location.reload() }, "Try again"))));
    return;
  }
  state.started = true;
  render();
}

start();
