// Two-factor authentication: the account's security card, the forced setup
// screen and the second step of signing in.
import {
  h, api, ApiError, toast, field, bindForm, formError, openDialog, fmtDate, fmtAgo,
  passkeysSupported, passkeysUnavailableReason, createPasskey, getPasskey,
} from "./lib.js";

const badge = (text, kind = "") => h("span", { class: "badge " + kind }, text);

// showRecoveryCodes displays new recovery codes once.
export function showRecoveryCodes(codes, then) {
  openDialog("Save your recovery codes", (close) => {
    const text = codes.join("\n");
    const download = () => {
      const a = h("a", { href: URL.createObjectURL(new Blob([text + "\n"], { type: "text/plain" })), download: "maildaemon-recovery-codes.txt" });
      document.body.append(a);
      a.click();
      setTimeout(() => { URL.revokeObjectURL(a.href); a.remove(); }, 0);
    };
    const copy = async () => {
      try { await navigator.clipboard.writeText(text); toast("Recovery codes copied."); }
      catch { toast("Copying is not allowed here. Select the codes and copy them by hand.", "bad"); }
    };
    return h("div", null,
      h("p", null, "If you lose your phone or passkey, each of these codes lets you sign in once instead. Store them somewhere safe, such as a password manager. They are shown only now."),
      h("ol", { class: "codes" }, codes.map((c) => h("li", null, c))),
      h("div", { class: "form-actions" },
        h("button", { type: "button", onclick: copy }, "Copy"),
        h("button", { type: "button", onclick: download }, "Download"),
        h("button", { type: "button", class: "primary", onclick: () => { close(); if (then) then(); } }, "I have saved them")));
  }, "");
}

// passwordDialog asks for the password before a sensitive change.
function passwordDialog({ title, message, confirmLabel, danger, action }) {
  openDialog(title, (close) => {
    const form = h("form", null,
      h("p", null, message),
      formError(),
      field({ label: "Your password", name: "password", type: "password", required: true, autocomplete: "current-password" }),
      h("div", { class: "form-actions" },
        h("button", { type: "button", onclick: close }, "Cancel"),
        h("button", { type: "submit", class: danger ? "danger solid" : "primary", "data-busy": "Working…" }, confirmLabel)));
    return bindForm(form, async (v) => { await action(v.password); close(); });
  });
}

function totpDialog(onDone) {
  openDialog("Set up an authenticator app", (close) => {
    const body = h("div", null, h("p", { class: "muted" }, "Preparing…"));
    api("POST", "/me/totp/setup").then((s) => {
      const form = h("form", null,
        h("ol", { class: "steps" },
          h("li", null, "Open an authenticator app on your phone, such as Microsoft Authenticator, Google Authenticator, Aegis or 1Password."),
          h("li", null, "Scan this QR code with it.",
            h("div", { class: "qr" }, h("img", { src: s.qr, alt: "QR code for your authenticator app", width: 200, height: 200 })),
            h("details", { class: "details" }, h("summary", null, "Cannot scan? Enter the key by hand"),
              h("p", { class: "user-code" }, s.secret.replace(/(.{4})/g, "$1 ").trim()),
              h("p", { class: "muted small" }, "Time-based, 6 digits, every 30 seconds."))),
          h("li", null, "Enter the 6-digit code the app shows.")),
        formError(),
        field({ label: "Code", name: "code", required: true, autocomplete: "one-time-code", maxlength: 7,
          placeholder: "123456" }),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary", "data-busy": "Checking…" }, "Turn on")));
      form.elements.code.setAttribute("inputmode", "numeric");
      bindForm(form, async (v) => {
        const r = await api("POST", "/me/totp/enable", { code: v.code });
        close();
        toast("The authenticator app is on.");
        if (r.recovery_codes && r.recovery_codes.length) showRecoveryCodes(r.recovery_codes, onDone);
        else onDone();
      });
      body.replaceChildren(form);
      form.elements.code.focus();
    }).catch((err) => body.replaceChildren(h("p", { class: "result bad" }, err.message)));
    return body;
  }, "");
}

function passkeyDialog(onDone) {
  openDialog("Add a passkey", (close) => {
    const form = h("form", null,
      h("p", null, "A passkey lets you sign in with your fingerprint, face, device PIN or a security key, instead of a password and code. It is stored on your device or in your password manager."),
      formError(),
      field({ label: "Name", name: "name", required: true, maxlength: 60, value: guessDeviceName(),
        help: "To recognize it later, for example \"Work laptop\" or \"YubiKey\"." }),
      h("div", { class: "form-actions" },
        h("button", { type: "button", onclick: close }, "Cancel"),
        h("button", { type: "submit", class: "primary", "data-busy": "Waiting for the passkey…" }, "Create passkey")));
    return bindForm(form, async (v) => {
      const opts = await api("POST", "/me/passkeys/options");
      const credential = await createPasskey(opts.publicKey);
      const r = await api("POST", "/me/passkeys", { challenge_id: opts.challenge_id, name: v.name, credential });
      close();
      toast(`Passkey "${r.passkey.name}" was added.`);
      if (r.recovery_codes && r.recovery_codes.length) showRecoveryCodes(r.recovery_codes, onDone);
      else onDone();
    });
  });
}

function guessDeviceName() {
  const ua = navigator.userAgent;
  return /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) ? "iPad" : /Android/.test(ua) ? "Android phone"
    : /Mac OS X/.test(ua) ? "Mac" : /Windows/.test(ua) ? "Windows PC" : /Linux/.test(ua) ? "Linux computer" : "My device";
}

// securityCard shows and manages the user's second factors. onChange runs
// after every change with the new security state.
export function securityCard(onChange = () => {}) {
  const card = h("section", { class: "card" }, h("h2", null, "Two-factor authentication"),
    h("p", { class: "muted" }, "Loading…"));

  async function load() {
    const s = await api("GET", "/me/security");
    const has = s.totp_enabled || s.passkeys.length > 0;
    const reload = async () => { const n = await load(); onChange(n); };

    const status = has ? badge("On", "ok") : s.required ? badge("Required by your administrator", "warn") : badge("Off");
    const pkReason = passkeysUnavailableReason();
    card.replaceChildren(...[
      h("h2", null, "Two-factor authentication ", status),
      h("p", { class: "muted" }, "Protects your account even if someone learns your password: signing in also needs your phone or a passkey."),

      h("div", { class: "factor" },
        h("div", null, h("h3", { class: "subhead" }, "Authenticator app"),
          h("p", { class: "muted small" }, s.totp_enabled
            ? "On. Signing in asks for the 6-digit code from your app."
            : "Get a 6-digit code from an app on your phone each time you sign in.")),
        s.totp_enabled
          ? h("button", { class: "small danger", onclick: () => passwordDialog({
              title: "Remove the authenticator app?", danger: true, confirmLabel: "Remove",
              message: "Codes from the app will no longer be accepted.",
              action: async (password) => { await api("DELETE", "/me/totp", { password }); toast("The authenticator app was removed."); await reload(); },
            }) }, "Remove")
          : h("button", { class: "small primary", onclick: () => totpDialog(reload) }, "Set up")),

      h("div", { class: "factor" },
        h("div", null, h("h3", { class: "subhead" }, "Passkeys"),
          h("p", { class: "muted small" }, "Sign in with your fingerprint, face, device PIN or a security key. A passkey works on its own, without your password."),
          pkReason ? h("p", { class: "warn-text small" }, pkReason) : null),
        h("button", { class: "small primary", disabled: !passkeysSupported(), onclick: () => passkeyDialog(reload) }, "Add passkey")),
      s.passkeys.length ? h("ul", { class: "plain-list" }, s.passkeys.map((k) => h("li", null,
        h("div", null, h("div", { class: "cell-main" }, k.name),
          h("div", { class: "cell-sub" }, `Added ${fmtDate(k.created_at)}` + (k.last_used_at ? `, last used ${fmtAgo(k.last_used_at)}` : ", not used yet"))),
        h("button", { class: "small danger", onclick: () => passwordDialog({
          title: `Remove the passkey "${k.name}"?`, danger: true, confirmLabel: "Remove",
          message: "You can no longer sign in with it. Also remove it from the device or password manager that stores it.",
          action: async (password) => { await api("DELETE", `/me/passkeys/${k.id}`, { password }); toast("The passkey was removed."); await reload(); },
        }) }, "Remove")))) : null,

      has ? h("div", { class: "factor" },
        h("div", null, h("h3", { class: "subhead" }, "Recovery codes"),
          h("p", { class: "muted small" }, `${s.recovery_codes_left} of 10 left. Each one signs you in once if you lose your phone or passkey.`)),
        h("button", { class: "small", onclick: () => passwordDialog({
          title: "Create new recovery codes?", confirmLabel: "Create new codes",
          message: "Your current recovery codes stop working.",
          action: async (password) => { const r = await api("POST", "/me/recovery-codes", { password }); showRecoveryCodes(r.recovery_codes, reload); },
        }) }, "Create new codes")) : null,
    ].filter(Boolean));
    return { ...s, has };
  }

  load().catch((err) => card.replaceChildren(h("h2", null, "Two-factor authentication"), h("p", { class: "result bad" }, err.message)));
  return card;
}

// mfaLoginStep is the second step of signing in after a correct password.
export function mfaLoginStep({ token, methods, onSignedIn, onCancel }) {
  let mode = methods.totp ? "totp" : methods.passkey ? "passkey" : "recovery";
  const root = h("div");

  function draw() {
    const form = h("form", null, formError());
    if (mode === "totp") {
      form.append(
        h("p", { class: "lead" }, "Enter the 6-digit code from your authenticator app."),
        field({ label: "Code", name: "code", required: true, autocomplete: "one-time-code", maxlength: 7, placeholder: "123456" }),
        h("button", { type: "submit", class: "primary block", "data-busy": "Checking…" }, "Verify"));
      form.elements.code.setAttribute("inputmode", "numeric");
    } else if (mode === "recovery") {
      form.append(
        h("p", { class: "lead" }, "Enter one of your recovery codes. Each code works once."),
        field({ label: "Recovery code", name: "recovery_code", required: true, autocomplete: "off", placeholder: "abcde-fghjk" }),
        h("button", { type: "submit", class: "primary block", "data-busy": "Checking…" }, "Verify"));
    } else {
      form.append(
        h("p", { class: "lead" }, "Confirm with your passkey."),
        !passkeysSupported() && h("p", { class: "result bad" }, passkeysUnavailableReason()),
        h("button", { type: "submit", class: "primary block", "data-busy": "Waiting for the passkey…", disabled: !passkeysSupported() }, "Use passkey"));
    }
    bindForm(form, async (v) => {
      try {
        if (mode === "passkey") {
          const opts = await api("POST", "/auth/passkey/options", { mfa_token: token });
          const credential = await getPasskey(opts.publicKey);
          await api("POST", "/auth/mfa", { mfa_token: token, challenge_id: opts.challenge_id, credential });
        } else {
          await api("POST", "/auth/mfa", { mfa_token: token, ...v });
        }
      } catch (err) {
        if (err instanceof ApiError && err.code === "mfa_expired") { toast(err.message, "bad"); onCancel(); return; }
        throw err;
      }
      await onSignedIn();
    });

    const other = [];
    if (mode !== "totp" && methods.totp) other.push(["totp", "Use the authenticator app"]);
    if (mode !== "passkey" && methods.passkey) other.push(["passkey", "Use a passkey"]);
    if (mode !== "recovery" && methods.recovery) other.push(["recovery", "Use a recovery code"]);
    root.replaceChildren(form,
      h("div", { class: "alt-methods" },
        other.map(([m, label]) => h("button", { type: "button", class: "ghost small", onclick: () => { mode = m; draw(); } }, label)),
        h("button", { type: "button", class: "ghost small", onclick: onCancel }, "Back")));
    const first = form.querySelector("input, button[type=submit]");
    if (first) setTimeout(() => first.focus(), 0);
  }
  draw();
  return root;
}

// passkeySignIn signs in with a passkey alone.
export async function passkeySignIn() {
  const opts = await api("POST", "/auth/passkey/options", {});
  const credential = await getPasskey(opts.publicKey);
  await api("POST", "/auth/passkey", { challenge_id: opts.challenge_id, credential });
}
