// Changing messages: one message or a selection, from the reader toolbar,
// the list's selection bar or a context menu. Every change goes through the
// bulk endpoint, so it means the same thing wherever it starts.
//
// A target is { ids: [...] } or { filter: {...} } (every message matching
// the list's filters), with count and, when known, msgs (the summaries).
import { h, api, toast } from "../lib.js";
import { icon, iconButton, popover, confirmPopover } from "../ui.js";
import { IMPORTANCE, folderPath, folderTree, plural, ROLE_ICON } from "./util.js";

export function messageActions(ctx) {
  const { st } = ctx;

  const VERB = {
    seen: "marked as read", unseen: "marked as unread", star: "starred", unstar: "unstarred",
    importance: "given a new importance", tag: "tagged", untag: "untagged", delete: "deleted",
    spam: "marked as spam", not_spam: "marked as not spam",
  };

  // act applies one action to a target and refreshes what changed.
  async function act(target, action, verb) {
    const body = target.filter ? { filter: target.filter, ...action } : { ids: target.ids, ...action };
    const r = await api("POST", "/mail/messages/bulk", body);
    if (target.count === 1 && r.failed.length) throw new Error(r.failed[0].reason);
    if (target.count > 1 || r.failed.length) {
      let msg = `${r.done.toLocaleString()} of ${plural(target.count, "message")} ${verb || VERB[action.type]}.`;
      if (r.failed.length) msg += ` ${r.failed.length.toLocaleString()} could not be changed: ${r.failed[0].reason}`;
      toast(msg, r.failed.length ? "bad" : "ok");
    }
    await ctx.changed(target, action);
    return r;
  }

  // ---- single-message state, applied at once in the view ----

  const one = (m) => ({ ids: [m.id], count: 1, msgs: [m] });
  const has = (target, test) => (target.msgs || []).some(test);
  const all = (target, test) => target.msgs && target.msgs.length && target.msgs.every(test);

  const toggleStar = (m) => act(one(m), { type: m.starred ? "unstar" : "star" }).catch((e) => toast(e.message, "bad"));

  // ---- spam ----

  const isSpam = (m) => m.spam || ctx.mailbox(m.mailbox_id)?.role === "junk";
  // spamAction is what the spam button does to a target: in the Junk folder, and on mail marked as spam, it takes the mark back.
  const spamAction = (target) => ((target.msgs?.length ? target.msgs.every(isSpam) : ctx.mailbox(st.view.mailbox)?.role === "junk")
    ? { type: "not_spam", label: "Not spam", icon: "check" } : { type: "spam", label: "Mark as spam", icon: "alert-octagon-outline" });
  const markSpam = async (target) => {
    const { type } = spamAction(target);
    try {
      await act(target, { type });
      if (target.count === 1) toast(type === "spam" ? "Marked as spam. The filter learns from it." : "Marked as not spam.");
    } catch (e) { toast(e.message, "bad"); }
  };
  const spamItem = (target) => { const a = spamAction(target); return { label: a.label, icon: a.icon, action: () => markSpam(target) }; };

  // senderItems make a spam rule for a sender with one click.
  function senderItems(m) {
    if (!m.from_address) return [];
    const rule = (type, name) => async () => {
      try {
        await api("POST", "/mail/rules", { name: `${name}: ${m.from_address}`.slice(0, 100), account_id: "", enabled: true, match_all: true, stop: false,
          conditions: [{ field: "from", op: "contains", value: `<${m.from_address}>` }], actions: [{ type }] });
        toast("Spam rule added. You find it under Rules.");
      } catch (e) { toast(e.message, "bad"); }
    };
    return [{ label: "Always spam from this sender", icon: "cancel", action: rule("spam", "Always spam") },
      { label: "Never spam from this sender", icon: "check", action: rule("not_spam", "Never spam") }];
  }

  // ---- menus ----

  function importanceItems(target) {
    const single = target.count === 1 && target.msgs ? target.msgs[0] : null;
    return IMPORTANCE.map(([v, label, ic]) => ({
      label, icon: ic, checked: single ? single.importance === v : undefined,
      action: () => act(target, { type: "importance", importance: v }),
    }));
  }

  // moveTargets lists the server folders a target can move to: folders of
  // the same account, on IMAP accounts.
  function moveTargets(target) {
    const accountIds = target.msgs ? new Set(target.msgs.map((m) => m.account_id))
      : new Set(st.accounts.map((a) => a.id));
    const current = target.msgs && target.msgs.length === 1 ? target.msgs[0].mailbox_id : null;
    return st.accounts.filter((a) => accountIds.has(a.id) && a.in_protocol === "imap").map((a) => [a,
      folderTree(st.mailboxes.filter((x) => x.account_id === a.id && !x.local)).filter(({ box }) => box.id !== current)])
      .filter(([, list]) => list.length);
  }

  function moveItems(target) {
    const groups = moveTargets(target);
    const items = [];
    groups.forEach(([a, list], i) => {
      if (groups.length > 1) { if (i) items.push("-"); items.push({ heading: a.name }); }
      for (const { box, depth } of list) {
        items.push({ label: " ".repeat(depth) + (box.role === "inbox" ? "Inbox" : box.name.split(box.delimiter || "\u0000").pop()),
          icon: ROLE_ICON[box.role] || "folder-outline",
          action: () => act(target, { type: "move", mailbox_id: box.id }, `moved to “${folderPath(box)}”`) });
      }
    });
    return items.length ? items : [{ label: "No folders to move to", disabled: true }];
  }
  const canMove = (target) => moveTargets(target).length > 0;

  // tagEditor edits the tags of a target in a popover: for one message,
  // toggles; for many, add or remove.
  async function tagEditor(anchor, target) {
    let known = [];
    try { known = (await api("GET", "/mail/tags")).map((t) => t.tag); } catch { /* typing still works */ }
    const single = target.count === 1 && target.msgs ? target.msgs[0] : null;
    popover(anchor, (close) => {
      const input = h("input", { type: "text", placeholder: "New tag", "aria-label": "New tag", maxlength: "40", autofocus: true,
        list: "md-tag-list" });
      const list = h("datalist", { id: "md-tag-list" }, known.map((t) => h("option", { value: t })));
      const err = h("p", { class: "result bad", role: "alert", hidden: true });
      const run = async (type, tag) => {
        err.hidden = true;
        try {
          await act(target, { type, tags: [tag] }, type === "tag" ? `tagged “${tag}”` : `untagged “${tag}”`);
          if (single) {
            single.tags = type === "tag" ? [...new Set([...(single.tags || []), tag])] : (single.tags || []).filter((t) => t !== tag);
            draw();
          } else close();
        } catch (e) { err.hidden = false; err.textContent = e.message; }
      };
      const box = h("div", { class: "tag-pick" });
      const draw = () => {
        const mine = new Set(single?.tags || []);
        const tags = [...new Set([...known, ...mine])].sort();
        box.replaceChildren(...(tags.length ? tags.map((t) => single
          ? h("label", { class: "tag-option" }, h("input", { type: "checkbox", checked: mine.has(t),
            onchange: (e) => run(e.target.checked ? "tag" : "untag", t) }), h("span", { class: "tag-chip" }, t))
          : h("div", { class: "tag-option" }, h("span", { class: "tag-chip" }, t), h("span", { class: "spacer" }),
            iconButton("tag-plus-outline", `Add “${t}”`, () => run("tag", t), { size: 18, cls: "small" }),
            iconButton("tag-remove-outline", `Remove “${t}”`, () => run("untag", t), { size: 18, cls: "small" })))
          : [h("p", { class: "muted small" }, "No tags yet.")]));
      };
      draw();
      const form = h("form", { class: "tag-new" }, input, list,
        h("button", { type: "submit", class: "small primary" }, icon("tag-plus-outline", { size: 18 }), "Add"));
      form.addEventListener("submit", (e) => {
        e.preventDefault();
        const t = input.value.trim().toLowerCase();
        if (!t) return;
        if (!known.includes(t)) known.push(t);
        input.value = "";
        run("tag", t);
      });
      return h("div", { class: "pop-body tag-editor" },
        h("h3", { class: "pop-title" }, single ? "Tags" : `Tags for ${plural(target.count, "message")}`),
        box, form, err,
        h("p", { class: "muted small" }, "Tags are kept in MailDaemon; mail servers do not store them."));
    }, { label: "Tags" });
  }

  // confirmDelete asks where to delete from, then to confirm, in one popover.
  function confirmDelete(anchor, target) {
    const what = target.count === 1 ? "this message" : plural(target.count, "message");
    const accounts = target.msgs ? target.msgs.map((m) => ctx.account(m.account_id)) : [];
    const anyServer = !target.msgs || target.msgs.some((m) => !ctx.mailbox(m.mailbox_id)?.local);
    const run = (fromServer) => act(target, { type: "delete", from_server: fromServer },
      fromServer ? "deleted here and queued for deletion on the server" : "deleted from MailDaemon");
    if (!anyServer) {
      return confirmPopover(anchor, { title: `Delete ${what}?`, danger: true, confirmLabel: "Delete",
        message: "It exists only in MailDaemon. This cannot be undone.", action: () => run(false) });
    }
    const pop3 = accounts.length && accounts.every((a) => a?.in_protocol === "pop3");
    return confirmPopover(anchor, {
      title: `Delete ${what}?`,
      choices: [
        { value: false, icon: "delete-outline", label: "Only in MailDaemon",
          help: "Stays on the mail server and is not downloaded again.",
          confirmTitle: `Delete ${what} from MailDaemon?`, confirmLabel: "Delete here",
          confirmMessage: "The mail server keeps its copy. You can delete it there later." },
        { value: true, icon: "server-outline", danger: true, label: "In MailDaemon and on the server",
          help: pop3 ? "Removes it from the server's mailbox for good." : "Removes it from its folder on the mail server for good.",
          confirmTitle: `Permanently delete ${what}?`, confirmLabel: "Delete everywhere",
          confirmMessage: "It is deleted here now and on the mail server shortly. This cannot be undone." +
            (target.count > 1 ? " Messages that exist only in MailDaemon are deleted here and reported." : "") },
      ],
      action: run,
    });
  }

  // targetItems are the menu items for a target (one message or several).
  function targetItems(target, anchor) {
    const items = [];
    const allSeen = all(target, (m) => m.seen), allStarred = all(target, (m) => m.starred);
    if (target.count > 1 || !allSeen) items.push({ label: "Mark as read", icon: "email-open-outline", action: () => act(target, { type: "seen" }) });
    if (target.count > 1 || allSeen) items.push({ label: "Mark as unread", icon: "email-mark-as-unread", action: () => act(target, { type: "unseen" }) });
    if (target.count > 1 || !allStarred) items.push({ label: "Star", icon: "star-outline", action: () => act(target, { type: "star" }) });
    if (target.count > 1 || allStarred || has(target, (m) => m.starred)) items.push({ label: "Remove star", icon: "star-off-outline", action: () => act(target, { type: "unstar" }) });
    items.push({ label: "Importance", icon: "chevron-double-up", items: () => importanceItems(target) });
    items.push({ label: "Tags…", icon: "tag-outline", action: () => tagEditor(anchor, target) });
    if (canMove(target)) items.push({ label: "Move to", icon: "folder-move-outline", items: () => moveItems(target) });
    items.push(spamItem(target));
    items.push("-", { label: "Delete…", icon: "delete-outline", danger: true, action: () => confirmDelete(anchor, target) });
    return items;
  }

  // messageItems is the context menu of one message.
  function messageItems(m, anchor) {
    const target = one(m);
    return [
      { label: "Open", icon: "email-open-outline", action: () => ctx.openMessage(m.id) },
      { label: "Reply", icon: "reply", action: () => ctx.reply(m, false) },
      { label: "Reply all", icon: "reply-all", action: () => ctx.reply(m, true) },
      { label: "Forward", icon: "share-outline", action: () => ctx.forward(m) },
      "-",
      ...targetItems(target, anchor).filter((x) => x !== "-" && !x.danger),
      ...senderItems(m),
      "-",
      { label: `Make a rule for mail from ${m.from_address || "this sender"}`, icon: "lightning-bolt-outline", disabled: !m.from_address,
        action: () => ctx.rules({ seed: { name: `Mail from ${m.from_name || m.from_address}`,
          conditions: [{ field: "from", op: "contains", value: m.from_address }], account_id: m.account_id } }) },
      st.ai.available ? { label: "Ask AI about this message", icon: "creation", action: () => ctx.ask({ messageId: m.id, subject: m.subject }) } : null,
      { label: "Download original", icon: "download", action: () => { location.href = `/api/v1/mail/messages/${m.id}/raw`; } },
      "-",
      { label: "Delete…", icon: "delete-outline", danger: true, action: () => confirmDelete(anchor, target) },
    ].filter(Boolean);
  }

  return { act, one, toggleStar, importanceItems, moveItems, canMove, tagEditor, confirmDelete, targetItems, messageItems,
    isSpam, spamAction, markSpam, spamItem, senderItems };
}

// importanceIcon shows a message's importance, when it is not normal.
export function importanceIcon(v, size = 16) {
  if (v === 1) return icon("chevron-double-up", { size, cls: "imp-high", label: "High importance" });
  if (v === -1) return icon("chevron-double-down", { size, cls: "imp-low", label: "Low importance" });
  return null;
}

