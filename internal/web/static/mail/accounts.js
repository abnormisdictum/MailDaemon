// Mail account settings: adding, editing, testing and removing accounts,
// with Microsoft sign-in.
import { h, api, ApiError, toast, field, bindForm, formError, openDialog, confirmAction } from "../lib.js";

export function accountEditor(ctx) {
  const { st } = ctx;
  let flowID = ""; // completed Microsoft sign-in for the open account dialog
  const PORTS = { imap: { tls: 993, starttls: 143, none: 143 }, pop3: { tls: 995, starttls: 110, none: 110 }, smtp: { tls: 465, starttls: 587, none: 25 } };
  const SECURITY = [["tls", "SSL/TLS (recommended)"], ["starttls", "STARTTLS"], ["none", "None (no encryption)"]];

  function accountDialog(a) {
    const isNew = !a;
    flowID = "";
    openDialog(isNew ? "Add mail account" : `Edit ${a.name}`, (close) => {
      const same = isNew || (a.smtp_username === a.in_username);
      const msOff = !st.providers.microsoft;
      const pwHelp = isNew ? "Some providers, such as Gmail, require an app password instead of your normal password."
        : "Stored encrypted. Leave empty to keep it.";
      const msBox = h("div", { class: "ms-signin" });
      const form = h("form", null,
        formError(),
        field({ label: "Sign-in method", name: "auth_method", type: "select", value: a?.auth_method || "password",
          options: [["password", "Password (any provider)"],
            ["oauth_microsoft", "Microsoft 365 or Outlook.com (sign in with Microsoft)", msOff && a?.auth_method !== "oauth_microsoft"]],
          help: msOff ? "Microsoft sign-in is off. A platform administrator can turn it on in System settings under Microsoft sign-in." : null }),
        msBox,
        h("div", { class: "grid-2" },
          field({ label: "Account name", name: "name", required: true, value: a?.name || "", maxlength: 100,
            help: "Shown in the folder list, for example Work or Personal." }),
          field({ label: "Email address", name: "email", type: "email", required: true, value: a?.email || "" })),
        field({ label: "Your name", name: "sender_name", value: a?.sender_name || "", maxlength: 100,
          help: "Shown to recipients of messages you send." }),

        h("h3", { class: "subhead" }, "Incoming mail"),
        h("div", { class: "grid-2" },
          field({ label: "Protocol", name: "in_protocol", type: "select", value: a?.in_protocol || "imap",
            options: [["imap", "IMAP: download every folder"], ["pop3", "POP3: download the inbox only"]] }),
          field({ label: "Security", name: "in_security", type: "select", value: a?.in_security || "tls", options: SECURITY })),
        h("div", { class: "grid-2" },
          field({ label: "Server", name: "in_host", required: true, value: a?.in_host || "", placeholder: "imap.example.com" }),
          field({ label: "Port", name: "in_port", type: "number", required: true, min: 1, max: 65535, value: a?.in_port || 993 })),
        h("div", { class: "grid-2" },
          field({ label: "Username", name: "in_username", required: true, value: a?.in_username || "", autocomplete: "off",
            help: "Usually your full email address." }),
          h("div", { class: "pw-field" }, field({ label: "Password", name: "in_password", type: "password", autocomplete: "new-password",
            placeholder: isNew ? "" : "Stored", help: pwHelp }))),

        h("h3", { class: "subhead" }, "Outgoing mail (SMTP)"),
        h("div", { class: "grid-2" },
          field({ label: "Server", name: "smtp_host", required: true, value: a?.smtp_host || "", placeholder: "smtp.example.com" }),
          field({ label: "Security", name: "smtp_security", type: "select", value: a?.smtp_security || "tls", options: SECURITY })),
        h("div", { class: "grid-2" },
          field({ label: "Port", name: "smtp_port", type: "number", required: true, min: 1, max: 65535, value: a?.smtp_port || 465 }),
          h("div")),
        h("div", { class: "pw-field" }, field({ label: "Use the same username and password as for incoming mail", name: "smtp_same", type: "checkbox", value: same })),
        h("div", { class: "grid-2 smtp-cred" },
          field({ label: "SMTP username", name: "smtp_username", value: a?.smtp_username || "", autocomplete: "off",
            help: "Leave empty if the server needs no sign-in." }),
          field({ label: "SMTP password", name: "smtp_password", type: "password", autocomplete: "new-password",
            placeholder: isNew ? "" : "Stored", help: isNew ? null : "Leave empty to keep it." })),
        field({ label: "Save a copy of sent messages in the server's Sent folder", name: "save_sent_to_server", type: "checkbox",
          value: a?.save_sent_to_server || false,
          help: "IMAP only. Uploads each message you send to the folder the server marks as Sent. Gmail and Microsoft 365 usually save sent mail themselves; turn this on only if your sent messages do not appear there." }),

        h("h3", { class: "subhead" }, "Sync"),
        h("div", { class: "grid-2" },
          field({ label: "Check for new mail every (minutes)", name: "sync_interval_minutes", type: "number", required: true,
            min: 1, max: 1440, value: a?.sync_interval_minutes || 5 }),
          field({ label: "Check automatically", name: "sync_enabled", type: "checkbox", value: a ? a.sync_enabled : true,
            help: "When off, mail is downloaded only when you press Sync." })),
        field({ label: "Instant delivery (IMAP IDLE)", name: "idle_mode", type: "select", value: a?.idle_mode || "inbox",
          options: [["inbox", "Watch the inbox: new mail arrives at once"], ["all", "Watch every folder (one connection each, at most 10)"], ["off", "Off: only check on the schedule above"]],
          help: (a?.idle_status ? a.idle_status + " " : "") + "IMAP only. MailDaemon keeps a connection open and the mail server tells it the moment something arrives, so you do not wait for the next check. Watching every folder needs one open connection per folder; some providers allow only about 10 to 15 connections per mailbox." }),
        h("p", { class: "muted small mb" }, "Downloading never changes anything on the server. Marking as read or unread, moving, and deleting with “and the server” are applied there."),
        a?.pending_changes ? h("div", { class: "banner" },
          h("p", null, `${a.pending_changes} change(s) are waiting to be applied on the server.` +
            (a.pending_changes_error ? ` Last error: ${a.pending_changes_error}` : "") +
            (a.changes_due_soon ? " MailDaemon is retrying by itself (5 times, every 3 seconds)."
              : " MailDaemon retries by itself, less and less often; Retry now tries at once.")),
          h("div", { class: "toolbar mt" },
            h("button", { type: "button", class: "small", onclick: async () => {
              await api("POST", `/mail/accounts/${a.id}/changes?action=retry`); toast("Retrying now."); close(); await ctx.reload(); ctx.poll(5000);
            } }, "Retry now"),
            h("button", { type: "button", class: "small danger", onclick: async () => {
              await api("POST", `/mail/accounts/${a.id}/changes?action=discard`); toast("Pending changes discarded. They stay applied in MailDaemon only."); close(); await ctx.reload();
            } }, "Discard them"))) : null,
        h("div", { class: "test-results", role: "status" }),
        h("div", { class: "form-actions" },
          !isNew ? h("button", { type: "button", class: "danger", onclick: () => removeAccount(a, close) }, "Remove account") : null,
          h("span", { class: "spacer" }),
          h("button", { type: "button", onclick: () => test(form, a) }, "Test connection"),
          h("button", { type: "submit", class: "primary" }, isNew ? "Add account" : "Save changes")));

      const el = form.elements;
      const sameBox = el.smtp_same;
      const creds = form.querySelector(".smtp-cred");
      const isMS = () => el.auth_method.value === "oauth_microsoft";
      const syncSame = () => {
        creds.hidden = sameBox.checked || isMS();
        form.querySelectorAll(".pw-field").forEach((x) => { x.hidden = isMS(); });
        el.idle_mode.disabled = el.in_protocol.value !== "imap";
        el.save_sent_to_server.disabled = el.in_protocol.value !== "imap";
        if (el.save_sent_to_server.disabled) el.save_sent_to_server.checked = false;
      };
      sameBox.addEventListener("change", syncSame);
      el.in_protocol.addEventListener("change", syncSame);

      const drawMS = (state) => {
        if (!isMS()) { msBox.replaceChildren(); return; }
        const signedIn = flowID || (a?.auth_method === "oauth_microsoft");
        msBox.replaceChildren(h("div", { class: "card ms-card" },
          state || h("p", null, flowID ? "Signed in with Microsoft. Save to keep this sign-in."
            : signedIn ? `Signed in with Microsoft as ${a.in_username}. Sign in again only if syncing reports that the sign-in expired.`
            : "Sign in with your Microsoft account to give MailDaemon access to this mailbox. Your Microsoft password is never seen by MailDaemon."),
          h("div", { class: "toolbar mt" }, h("button", { type: "button", class: signedIn ? "" : "primary", onclick: startMS },
            signedIn ? "Sign in again" : "Sign in with Microsoft"))));
      };
      async function startMS() {
        let r;
        try { r = await api("POST", "/mail/oauth/microsoft/start"); } catch (err) { drawMS(h("p", { class: "result bad" }, err.message)); return; }
        const code = h("strong", { class: "user-code" }, r.user_code);
        drawMS(h("div", null,
          h("p", null, "1. Open ", h("a", { href: r.verification_uri, target: "_blank", rel: "noopener noreferrer" }, r.verification_uri),
            " on any device."),
          h("p", null, "2. Enter this code: ", code, " ",
            h("button", { type: "button", class: "small", onclick: () => navigator.clipboard?.writeText(r.user_code).then(() => toast("Code copied.")) }, "Copy")),
          h("p", { class: "muted small" }, "3. Sign in and accept. This window updates by itself. The code is valid for " + Math.round(r.expires_in / 60) + " minutes.")));
        const pollMS = async () => {
          if (!form.isConnected) return;
          let p;
          try { p = await api("POST", "/mail/oauth/microsoft/poll", { flow_id: r.flow_id }); } catch (err) { drawMS(h("p", { class: "result bad" }, err.message)); return; }
          if (p.status === "pending") { setTimeout(pollMS, Math.max(2, r.interval) * 1000); return; }
          if (p.status !== "done") { drawMS(h("p", { class: "result bad" }, p.detail)); return; }
          flowID = r.flow_id;
          if (p.email) {
            if (!el.email.value) el.email.value = p.email;
            el.in_username.value = p.email;
            if (!el.name.value) el.name.value = p.email.split("@")[1] || "Microsoft";
          }
          drawMS(h("p", { class: "result ok" }, `Signed in as ${p.email || "your Microsoft account"}. Save to finish.`));
        };
        setTimeout(pollMS, Math.max(2, r.interval) * 1000);
      }
      el.auth_method.addEventListener("change", () => {
        if (isMS()) {
          el.in_host.value = "outlook.office365.com";
          el.in_security.value = "tls";
          el.in_port.value = el.in_protocol.value === "pop3" ? 995 : 993;
          el.smtp_host.value = "smtp.office365.com";
          el.smtp_security.value = "starttls";
          el.smtp_port.value = 587;
        }
        syncSame();
        drawMS();
      });
      syncSame();
      drawMS();
      const setPort = (proto, secName, portName) => { el[portName].value = PORTS[proto][el[secName].value]; };
      el.in_protocol.addEventListener("change", () => setPort(el.in_protocol.value, "in_security", "in_port"));
      el.in_security.addEventListener("change", () => setPort(el.in_protocol.value, "in_security", "in_port"));
      el.smtp_security.addEventListener("change", () => setPort("smtp", "smtp_security", "smtp_port"));
      if (isNew) {
        el.email.addEventListener("change", () => {
          const email = el.email.value.trim();
          const domain = email.split("@")[1];
          if (!el.in_username.value) el.in_username.value = email;
          if (domain && !el.in_host.value) el.in_host.value = `${el.in_protocol.value}.${domain}`;
          if (domain && !el.smtp_host.value) el.smtp_host.value = `smtp.${domain}`;
          if (!el.name.value && domain) el.name.value = domain;
        });
      }
      return bindForm(form, async () => {
        const body = payload(form, a);
        const saved = isNew ? await api("POST", "/mail/accounts", body) : await api("PUT", `/mail/accounts/${a.id}`, body);
        close();
        toast(isNew ? `${saved.name} was added. Downloading mail in the background.` : "Account saved. Checking for new mail.");
        await ctx.reload();
        ctx.poll(5000);
      });
    }, "wide");
  }

  function payload(form, a) {
    const el = form.elements;
    const same = el.smtp_same.checked;
    return {
      name: el.name.value, email: el.email.value, sender_name: el.sender_name.value,
      in_protocol: el.in_protocol.value, in_host: el.in_host.value, in_port: Number(el.in_port.value),
      in_security: el.in_security.value, in_username: el.in_username.value, in_password: el.in_password.value || null,
      smtp_host: el.smtp_host.value, smtp_port: Number(el.smtp_port.value), smtp_security: el.smtp_security.value,
      smtp_username: same ? el.in_username.value : el.smtp_username.value,
      smtp_password: same ? (el.in_password.value || null) : (el.smtp_password.value || null),
      sync_interval_minutes: Number(el.sync_interval_minutes.value), sync_enabled: el.sync_enabled.checked,
      auth_method: el.auth_method.value, oauth_flow_id: flowID || "", save_sent_to_server: el.save_sent_to_server.checked, idle_mode: el.idle_mode.value,
      account_id: a ? a.id : undefined,
    };
  }

  async function test(form, a) {
    const out = form.querySelector(".test-results");
    out.replaceChildren(h("p", { class: "muted small" }, "Connecting to both servers…"));
    try {
      const r = await api("POST", "/mail/accounts/test", payload(form, a));
      if (r.username && form.elements.in_username.value !== r.username) {
        // Outlook knows the mailbox by another of the account's addresses.
        form.elements.in_username.value = r.username;
      }
      const line = (label, c) => h("p", { class: "result " + (c.ok ? "ok" : "bad") }, `${label}: ${c.detail}`);
      out.replaceChildren(line("Incoming", r.incoming), line("Outgoing", r.smtp));
    } catch (err) {
      out.replaceChildren(h("p", { class: "result bad" }, err.message));
      if (err instanceof ApiError && err.field && form.elements[err.field]) form.elements[err.field].focus();
    }
  }

  function removeAccount(a, closeEdit) {
    confirmAction({
      title: `Remove ${a.name}?`,
      message: `Removes the account and every message downloaded from it from MailDaemon. Nothing is deleted on the mail server.`,
      confirmLabel: "Remove account",
      requireText: a.name,
      action: async () => {
        await api("DELETE", `/mail/accounts/${a.id}`);
        closeEdit();
        if (st.open && st.open.account_id === a.id) ctx.closeReader();
        toast(`${a.name} was removed.`);
        await ctx.reload();
        ctx.showView({ mailbox: null });
      },
    });
  }
  return { accountDialog };
}
