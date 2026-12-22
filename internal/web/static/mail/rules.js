// Rules: sort mail into folders, mark it, star it, set its importance, tag
// it or delete it. Rules run on new mail; running one on existing mail is
// an explicit action with a preview. Spam rules (this is spam, this never is)
// have a heading of their own, together with the spam filter's settings.
import { h, api, toast, openDialog, formError, ApiError } from "../lib.js";
import { icon, iconButton, menu, confirmPopover, onContext } from "../ui.js";
import { spamSettings, isSpamRule } from "./spam.js";
import { folderTree, folderLabel, plural, IMPORTANCE } from "./util.js";

const FIELDS = [
  ["from", "Sender"], ["to", "Recipients (To and Cc)"], ["subject", "Subject"], ["body", "Text"],
  ["any", "Sender, recipients, subject or text"], ["tag", "Tag"], ["has_attachment", "Attachments"],
  ["starred", "Star"], ["importance", "Importance"], ["folder", "Folder"], ["size_kb", "Size in KB"],
];
const TEXT_OPS = [["contains", "contains"], ["not_contains", "does not contain"], ["is", "is"], ["is_not", "is not"],
  ["starts_with", "starts with"], ["ends_with", "ends with"]];
const OPS = {
  tag: [["is", "is"], ["is_not", "is not"]], folder: [["is", "is"], ["is_not", "is not"]],
  has_attachment: [["is", "is"]], starred: [["is", "is"]], importance: [["is", "is"]],
  size_kb: [["greater", "is larger than"], ["less", "is smaller than"]],
};
const opsFor = (f) => OPS[f] || TEXT_OPS;

const ACTIONS = [
  ["move", "Move to folder", "folder-move-outline"], ["seen", "Mark as read", "email-open-outline"],
  ["unseen", "Mark as unread", "email-mark-as-unread"], ["star", "Star", "star-outline"], ["unstar", "Remove the star", "star-off-outline"],
  ["importance", "Set importance", "chevron-double-up"], ["tag", "Add tags", "tag-plus-outline"], ["untag", "Remove tags", "tag-remove-outline"],
  ["delete", "Delete", "delete-outline"],
];

const SPAM_ACTIONS = [["spam", "It is spam"], ["not_spam", "It is never spam"]];

const select = (options, value, label, onchange) => {
  const el = h("select", { "aria-label": label }, options.map(([v, l]) => h("option", { value: v }, l)));
  el.value = value;
  el.addEventListener("change", () => onchange(el.value));
  return el;
};

export function ruleManager(ctx) {
  const { st } = ctx;

  // folderOptions lists folders as select options, optionally only server
  // folders of one account.
  function folderOptions({ accountId = "", serverOnly = false } = {}) {
    const out = [];
    for (const a of st.accounts) {
      if (accountId && a.id !== accountId) continue;
      if (serverOnly && a.in_protocol !== "imap") continue;
      for (const { box, depth } of folderTree(st.mailboxes.filter((b) => b.account_id === a.id && (!serverOnly || !b.local)))) {
        out.push([box.id, `${a.name} / ${" ".repeat(depth)}${folderLabel(box)}`]);
      }
    }
    return out;
  }

  const ruleBody = (r) => ({ name: r.name, account_id: r.account_id || "", enabled: r.enabled !== false, match_all: r.match_all !== false,
    conditions: r.conditions, actions: r.actions, stop: !!r.stop });

  // ---- the list of rules ----

  async function open({ accountId = "", seed = null } = {}) {
    let list = await api("GET", "/mail/rules");
    openDialog("Rules", (close) => {
      const box = h("div", { class: "rules" });
      const filter = spamSettings();
      const reload = async () => { list = await api("GET", "/mail/rules"); draw(); };

      async function save(r, changes) {
        await api("PUT", `/mail/rules/${r.id}`, ruleBody({ ...r, ...changes }));
        await reload();
      }

      // swap exchanges the places of two rules.
      async function swap(a, b) {
        const ids = list.map((r) => (r === a ? b : r === b ? a : r).id);
        await api("POST", "/mail/rules/order", { ids });
        await reload();
      }

      async function run(r, anchor) {
        const pv = await api("POST", "/mail/rules/preview", ruleBody(r));
        confirmPopover(anchor, {
          title: `Run “${r.name}” on existing mail?`,
          message: pv.matched
            ? `It matches ${plural(pv.matched, "message")} among your newest ${pv.scanned.toLocaleString()}: ${pv.description}`
            : `No message among your newest ${pv.scanned.toLocaleString()} matches.`,
          confirmLabel: pv.matched ? `Apply to ${plural(pv.matched, "message")}` : "Nothing to do",
          danger: r.actions.some((a) => a.type === "delete"),
          action: async () => {
            if (!pv.matched) return;
            const o = await api("POST", `/mail/rules/${r.id}/run`);
            toast(`${plural(o.changed, "message")} changed.` + (o.errors?.length ? ` ${o.errors.length} problem(s): ${o.errors[0]}` : ""), o.errors?.length ? "bad" : "ok");
            await ctx.reload();
          },
        });
      }

      function remove(r, anchor) {
        confirmPopover(anchor, { title: `Delete the rule “${r.name}”?`, danger: true, confirmLabel: "Delete rule",
          message: "Mail it already sorted stays where it is.",
          action: async () => { await api("DELETE", `/mail/rules/${r.id}`); await reload(); } });
      }

      function ruleRow(r, i, group) {
        let item;
        const items = () => [
          { label: "Edit…", icon: "pencil-outline", action: () => edit(r, reload) },
          { label: r.enabled ? "Turn off" : "Turn on", icon: r.enabled ? "cancel" : "check", action: () => save(r, { enabled: !r.enabled }) },
          { label: "Run on existing mail…", icon: "play", action: () => run(r, item) },
          "-",
          { label: "Move up", icon: "arrow-up", disabled: i === 0, action: () => swap(r, group[i - 1]) },
          { label: "Move down", icon: "arrow-down", disabled: i === group.length - 1, action: () => swap(r, group[i + 1]) },
          "-",
          { label: "Delete…", icon: "delete-outline", danger: true, action: () => remove(r, item) },
        ];
        const toggle = h("input", { type: "checkbox", class: "switch", checked: r.enabled, "aria-label": `Rule “${r.name}” is on`,
          title: r.enabled ? "On: click to turn off" : "Off: click to turn on" });
        toggle.addEventListener("change", () => save(r, { enabled: toggle.checked }).catch((e) => { toast(e.message, "bad"); toggle.checked = !toggle.checked; }));
        item = h("li", { class: "rule" + (r.enabled ? "" : " off") },
          toggle,
          h("div", { class: "rule-text" },
            h("div", { class: "cell-main" }, r.name, r.created_by === "ai" ? h("span", { class: "badge accent", title: "Created by the AI assistant, with your confirmation" }, "AI") : null),
            h("div", { class: "cell-sub" }, r.description)),
          iconButton("play", "Run on existing mail", (e) => run(r, e.currentTarget).catch((err) => toast(err.message, "bad")), { cls: "ghost" }),
          iconButton("pencil-outline", "Edit", () => edit(r, reload), { cls: "ghost" }),
          iconButton("dots-vertical", "More", (e) => menu(e.currentTarget, items(), { align: "end" }), { cls: "ghost" }));
        onContext(item, items);
        return item;
      }

      // section is one kind of rules under its heading, with a button to add one.
      const section = (ic, title, help, group, empty, add, extra) => h("section", { class: "rule-section" },
        h("div", { class: "rule-section-head" }, icon(ic, { size: 20 }), h("h3", null, title), h("span", { class: "grow" }),
          h("button", { type: "button", class: "small", onclick: add }, icon("plus", { size: 18 }), "New rule")),
        extra || null,
        h("p", { class: "muted small" }, help),
        group.length ? h("ol", { class: "rule-list" }, group.map((r, i) => ruleRow(r, i, group))) : h("p", { class: "muted rule-none" }, empty));

      function draw() {
        const shown = accountId ? list.filter((r) => !r.account_id || r.account_id === accountId) : list;
        box.replaceChildren(
          section("lightning-bolt-outline", "Mail rules",
            "They run in order on new mail as it arrives in an inbox (or in a folder a rule names). Old mail is changed only when you run a rule on it.",
            shown.filter((r) => !isSpamRule(r)), "No rules yet. A rule can move, mark, star, tag or delete mail as it arrives.",
            () => edit({ account_id: accountId }, reload)),
          section("alert-octagon-outline", "Spam", "Your spam rules come before the filter: the first that matches decides.",
            shown.filter(isSpamRule), "No spam rules yet. A spam rule says which mail is always spam, or never.",
            () => edit({ account_id: accountId, actions: [{ type: "spam" }] }, reload), filter),
          h("div", { class: "form-actions" }, h("button", { type: "button", onclick: close }, "Close")));
      }
      draw();
      if (seed) setTimeout(() => edit(seed, reload), 0);
      return box;
    }, "wide");
  }

  // ---- the rule editor ----

  function edit(existing, onSaved) {
    const r = {
      id: existing.id || "", name: existing.name || "", account_id: existing.account_id || "",
      enabled: existing.enabled !== false, match_all: existing.match_all !== false, stop: !!existing.stop,
      conditions: (existing.conditions?.length ? existing.conditions : [{ field: "from", op: "contains", value: "" }]).map((c) => ({ ...c })),
      actions: (existing.actions?.length ? existing.actions : [{ type: "move", mailbox_id: "" }]).map((a) => ({ ...a })),
    };
    const forSpam = isSpamRule(r);
    openDialog(r.id ? `Edit rule “${r.name}”` : forSpam ? "New spam rule" : "New rule", (close) => {
      const body = h("div", { class: "rule-editor" });
      const err = formError();
      const preview = h("div", { class: "rule-preview", "aria-live": "polite" });
      let known = [];
      api("GET", "/mail/tags").then((t) => { known = t.map((x) => x.tag); draw(); }).catch(() => {});

      const condValue = (c) => {
        const set = (v) => { c.value = v; };
        switch (c.field) {
          case "has_attachment": if (!["true", "false"].includes(c.value)) c.value = "true";
            return select([["true", "present"], ["false", "absent"]], c.value, "Value", set);
          case "starred": if (!["true", "false"].includes(c.value)) c.value = "true";
            return select([["true", "set"], ["false", "not set"]], c.value, "Value", set);
          case "importance": if (!["1", "0", "-1"].includes(c.value)) c.value = "1";
            return select(IMPORTANCE.map(([v, l]) => [String(v), l.replace(" importance", "")]), c.value, "Value", set);
          case "folder": {
            const opts = folderOptions({ accountId: r.account_id });
            if (!opts.some(([v]) => v === c.value)) c.value = opts[0]?.[0] || "";
            return select(opts, c.value, "Folder", set);
          }
          default: {
            const input = h("input", { type: c.field === "size_kb" ? "number" : "text", value: c.value, min: c.field === "size_kb" ? "0" : null,
              "aria-label": "Value", placeholder: c.field === "tag" ? "tag" : "text", list: c.field === "tag" ? "rule-tags" : null });
            input.addEventListener("input", () => set(input.value));
            return input;
          }
        }
      };

      const actionValue = (a) => {
        switch (a.type) {
          case "move": {
            const opts = folderOptions({ accountId: r.account_id, serverOnly: true });
            if (!opts.some(([v]) => v === a.mailbox_id)) a.mailbox_id = opts[0]?.[0] || "";
            return opts.length ? select(opts, a.mailbox_id, "Folder", (v) => { a.mailbox_id = v; })
              : h("span", { class: "muted small" }, "No server folders to move to.");
          }
          case "importance": a.importance = a.importance ?? 1;
            return select(IMPORTANCE.map(([v, l]) => [String(v), l]), String(a.importance), "Importance", (v) => { a.importance = Number(v); });
          case "tag": case "untag": {
            const input = h("input", { type: "text", value: (a.tags || []).join(", "), placeholder: "tags, separated by commas",
              "aria-label": "Tags", list: "rule-tags" });
            input.addEventListener("input", () => { a.tags = input.value.split(",").map((t) => t.trim()).filter(Boolean); });
            return input;
          }
          case "delete": {
            const cb = h("input", { type: "checkbox", checked: !!a.from_server });
            cb.addEventListener("change", () => { a.from_server = cb.checked; });
            return h("label", { class: "inline-check" }, cb, "also on the mail server");
          }
          default: return h("span");
        }
      };

      const spamChoice = () => h("div", { class: "rule-rows" },
        select(SPAM_ACTIONS, r.actions[0].type, "Is it spam", (v) => { r.actions = [{ type: v }]; }));

      const actionRows = (stop) => [
        h("div", { class: "rule-rows" }, r.actions.map((a, i) => h("div", { class: "rule-row" },
          select(ACTIONS.map(([v, l]) => [v, l]), a.type, "Action", (v) => { r.actions[i] = { type: v }; draw(); }),
          actionValue(a),
          iconButton("close", "Remove this action", () => { r.actions.splice(i, 1); draw(); }, { cls: "ghost", disabled: r.actions.length === 1 })))),
        h("button", { type: "button", class: "small ghost", onclick: () => { r.actions.push({ type: "tag", tags: [] }); draw(); },
          disabled: r.actions.length >= 10 }, icon("plus", { size: 18 }), "Add action"),
        h("label", { class: "inline-check mt" }, stop, "Stop: do not run later rules on a message this rule matched")];

      function draw() {
        const name = h("input", { type: "text", value: r.name, maxlength: "100", "aria-label": "Rule name", placeholder: "For example: Newsletters" });
        name.addEventListener("input", () => { r.name = name.value; });
        const account = select([["", "Every account"], ...st.accounts.map((a) => [a.id, a.name])], r.account_id, "Account",
          (v) => { r.account_id = v; draw(); });
        const matchAll = select([["all", "all"], ["any", "any"]], r.match_all ? "all" : "any", "Match", (v) => { r.match_all = v === "all"; });
        const stop = h("input", { type: "checkbox", checked: r.stop });
        stop.addEventListener("change", () => { r.stop = stop.checked; });
        body.replaceChildren(
          h("datalist", { id: "rule-tags" }, known.map((t) => h("option", { value: t }))),
          h("div", { class: "grid-2" },
            h("label", { class: "inline-field" }, "Name", name),
            h("label", { class: "inline-field" }, "For mail of", account)),
          h("h3", { class: "subhead" }, "When a message matches ", matchAll, " of these conditions"),
          h("div", { class: "rule-rows" }, r.conditions.map((c, i) => h("div", { class: "rule-row" },
            select(FIELDS, c.field, "Field", (v) => {
              c.field = v;
              if (!opsFor(v).some(([o]) => o === c.op)) c.op = opsFor(v)[0][0];
              c.value = "";
              draw();
            }),
            select(opsFor(c.field), c.op, "Test", (v) => { c.op = v; }),
            condValue(c),
            iconButton("close", "Remove this condition", () => { r.conditions.splice(i, 1); draw(); }, { cls: "ghost", disabled: r.conditions.length === 1 })))),
          h("button", { type: "button", class: "small ghost", onclick: () => { r.conditions.push({ field: "subject", op: "contains", value: "" }); draw(); },
            disabled: r.conditions.length >= 20 }, icon("plus", { size: 18 }), "Add condition"),
          h("h3", { class: "subhead" }, "Then"),
          ...(forSpam ? [spamChoice()] : actionRows(stop)));
      }
      draw();

      const send = () => ruleBody(r);
      async function doPreview() {
        err.textContent = "";
        preview.replaceChildren(h("p", { class: "muted small" }, "Checking your mail…"));
        try {
          const pv = await api("POST", "/mail/rules/preview", send());
          preview.replaceChildren(
            h("p", null, icon("information-outline", { size: 18 }), pv.description),
            h("p", { class: "small" }, pv.matched
              ? `It would match ${plural(pv.matched, "message")} among your newest ${pv.scanned.toLocaleString()}. Saving does not change them; use Run to apply it to existing mail.`
              : `No message among your newest ${pv.scanned.toLocaleString()} matches it.`),
            pv.examples.length ? h("ul", { class: "examples" }, pv.examples.map((x) => h("li", null,
              h("button", { type: "button", class: "link", onclick: () => ctx.openMessage(x.id) }, x.subject || "(no subject)"),
              h("span", { class: "muted" }, ` · ${x.from} · ${x.date}`)))) : null);
        } catch (e) {
          preview.replaceChildren();
          err.textContent = e.message;
        }
      }
      async function doSave(btn) {
        err.textContent = "";
        btn.disabled = true;
        try {
          if (!r.name.trim()) throw new ApiError({ detail: "Give the rule a name." });
          if (r.id) await api("PUT", `/mail/rules/${r.id}`, send());
          else await api("POST", "/mail/rules", send());
          close();
          toast("Rule saved.");
          await onSaved();
        } catch (e) {
          err.textContent = e.message;
          btn.disabled = false;
        }
      }
      return h("div", null, err, body, preview,
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "button", onclick: doPreview }, icon("eye-outline", { size: 18 }), "Preview"),
          h("button", { type: "button", class: "primary", onclick: (e) => doSave(e.currentTarget) }, "Save rule")));
    }, "wide");
  }

  return { open };
}
