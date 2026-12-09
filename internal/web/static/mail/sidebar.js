// The folder pane: accounts with their folder trees, tags, and the actions
// on them (context menus, folder management, sync).
import { h, api, toast, fmtAgo, openDialog, field, bindForm, formError } from "../lib.js";
import { icon, iconButton, menu, onContext, confirmPopover } from "../ui.js";
import { folderTree, folderLabel, folderPath, ROLE_ICON, loadPref, savePref, plural } from "./util.js";

const COLLAPSED = "md-collapsed-accounts";
const COLLAPSED_FOLDERS = "md-collapsed-folders";

export function sidebar(ctx) {
  const { st } = ctx;
  const el = h("aside", { class: "mail-side", "aria-label": "Folders" });
  const collapsed = new Set(loadPref(COLLAPSED, []));
  const collapsedFolders = new Set(loadPref(COLLAPSED_FOLDERS, []));

  function syncStatus(a) {
    if (a.pending_changes && a.changes_due_soon) {
      return h("span", { class: "muted small", title: a.pending_changes_error || "" },
        a.pending_changes_error ? `Retrying ${a.pending_changes} change(s) on the server…` : `Applying ${a.pending_changes} change(s) on the server…`);
    }
    if (a.pending_changes_error) {
      return h("span", { class: "small bad-text", title: a.pending_changes_error },
        `${a.pending_changes} change(s) not applied on the server: ${a.pending_changes_error}`);
    }
    if (a.pending_changes) return h("span", { class: "muted small" }, `${a.pending_changes} change(s) waiting for the server`);
    if (a.sync_requested) return h("span", { class: "muted small" }, "Syncing…");
    if (a.last_sync_error) {
      const warnOnly = a.last_sync_error.startsWith("Skipped");
      return h("span", { class: "small " + (warnOnly ? "warn-text" : "bad-text"), title: a.last_sync_error },
        warnOnly ? a.last_sync_error : "Sync failed: " + a.last_sync_error);
    }
    if (!a.sync_enabled) return h("span", { class: "muted small" }, "Automatic sync is off");
    return h("span", { class: "muted small" }, a.last_sync_ok_at ? `Synced ${fmtAgo(a.last_sync_ok_at)}` : "Waiting for first sync");
  }

  const isActive = (view) => st.view.mailbox === view.mailbox && (st.view.tag || "") === (view.tag || "");

  function entry({ view, label, iconName, unread, title, depth = 0, twisty, items }) {
    const active = isActive(view);
    const btn = h("button", {
      type: "button", class: "folder" + (active ? " active" : ""), title: title || label,
      "aria-current": active ? "true" : null, style: depth ? { paddingLeft: `${0.5 + depth * 0.9}rem` } : null,
      onclick: () => ctx.showView(view),
    }, twisty || null, icon(iconName, { size: 18 }), h("span", { class: "folder-name" }, label),
    unread ? h("span", { class: "count", "aria-label": `${unread} unread` }, String(unread)) : null);
    if (items) onContext(btn, items);
    return btn;
  }

  // ---- menus ----

  function accountItems(a) {
    return [
      { label: "Sync now", icon: "sync", action: () => syncNow(a) },
      a.in_protocol === "imap" ? { label: "New folder…", icon: "folder-plus-outline", action: () => folderDialog(a, null) } : null,
      { label: "Show all mail of this account", icon: "email-multiple-outline", action: () => ctx.showView({ mailbox: "", account: a.id }) },
      "-",
      { label: "Rules…", icon: "lightning-bolt-outline", action: () => ctx.rules({ accountId: a.id }) },
      st.ai.available ? { label: "Ask AI about this account", icon: "creation", action: () => ctx.ask({ accountId: a.id }) } : null,
      "-",
      { label: "Account settings…", icon: "cog-outline", action: () => ctx.editAccount(a) },
    ].filter(Boolean);
  }

  function folderItems(a, b, anchor) {
    const server = a.in_protocol === "imap" && !b.local;
    const special = b.role === "inbox" || b.local;
    return [
      { label: "Open", icon: "folder-outline", action: () => ctx.showView({ mailbox: b.id }) },
      b.unseen ? { label: "Mark all as read", icon: "email-open-outline", action: () => markAllRead(b, anchor) } : null,
      { label: "Sync account now", icon: "sync", action: () => syncNow(a) },
      "-",
      server ? { label: "New subfolder…", icon: "folder-plus-outline", action: () => folderDialog(a, b) } : null,
      server && !special ? { label: "Rename…", icon: "folder-edit-outline", action: () => renameDialog(b) } : null,
      server ? { label: "Make a rule that moves mail here…", icon: "lightning-bolt-outline",
        action: () => ctx.rules({ seed: { name: `Move to ${folderLabel(b)}`, account_id: a.id, conditions: [],
          actions: [{ type: "move", mailbox_id: b.id }] } }) } : null,
      st.ai.available ? { label: "Ask AI about this folder", icon: "creation", action: () => ctx.ask({ accountId: a.id, mailboxId: b.id }) } : null,
      server && !special ? "-" : null,
      server && !special ? { label: "Delete folder…", icon: "folder-remove-outline", danger: true, action: () => deleteFolder(a, b, anchor) } : null,
    ].filter(Boolean);
  }

  function paneItems() {
    return [
      { label: "New message", icon: "email-edit-outline", disabled: !st.accounts.length, action: () => ctx.compose({}) },
      { label: "Add mail account…", icon: "email-plus-outline", action: () => ctx.editAccount(null) },
      { label: "Rules…", icon: "lightning-bolt-outline", disabled: !st.accounts.length, action: () => ctx.rules({}) },
    ];
  }

  // ---- folder operations ----

  async function syncNow(a) {
    await api("POST", `/mail/accounts/${a.id}/sync`);
    a.sync_requested = true;
    draw();
    toast(`Checking ${a.name} for new mail…`);
    ctx.poll(5000);
  }

  function markAllRead(b, anchor) {
    confirmPopover(anchor, {
      title: `Mark ${plural(b.unseen, "message")} in “${folderLabel(b)}” as read?`,
      message: "They are marked as read here and on the mail server.", confirmLabel: "Mark as read",
      action: () => ctx.actions.act({ filter: { mailbox: b.id, unread: "1" }, count: b.unseen }, { type: "seen" }),
    });
  }

  function folderDialog(a, parent) {
    openDialog(parent ? `New folder in “${folderLabel(parent)}”` : `New folder in ${a.name}`, (close) => {
      const form = h("form", null, formError(),
        field({ label: "Folder name", name: "name", required: true, maxlength: 200,
          help: "The folder is created on the mail server and kept in sync." }),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary", "data-busy": "Creating…" }, "Create folder")));
      return bindForm(form, async (v) => {
        const mb = await api("POST", "/mail/mailboxes", { account_id: a.id, parent_id: parent ? parent.id : "", name: v.name });
        close();
        toast(`Folder “${folderLabel(mb)}” created on the server.`);
        if (parent) { collapsedFolders.delete(parent.id); savePref(COLLAPSED_FOLDERS, [...collapsedFolders]); }
        await ctx.reload();
      });
    });
  }

  function renameDialog(b) {
    openDialog(`Rename “${folderLabel(b)}”`, (close) => {
      const form = h("form", null, formError(),
        field({ label: "New name", name: "name", required: true, maxlength: 200, value: folderLabel(b) }),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Cancel"),
          h("button", { type: "submit", class: "primary", "data-busy": "Renaming…" }, "Rename")));
      return bindForm(form, async (v) => {
        await api("PATCH", `/mail/mailboxes/${b.id}`, { name: v.name });
        close();
        toast("Folder renamed on the server.");
        await ctx.reload();
      });
    });
  }

  function deleteFolder(a, b, anchor) {
    const subs = st.mailboxes.filter((x) => x.account_id === a.id && b.delimiter && x.name.startsWith(b.name + b.delimiter));
    const total = b.total + subs.reduce((n, x) => n + x.total, 0);
    confirmPopover(anchor, {
      title: `Delete the folder “${folderLabel(b)}”?`, danger: true, confirmLabel: "Delete folder",
      message: `Deletes it${subs.length ? ` and ${plural(subs.length, "subfolder")}` : ""} with ${plural(total, "message")} on ${a.in_host} and in MailDaemon. This cannot be undone.`,
      action: async () => {
        await api("DELETE", `/mail/mailboxes/${b.id}`);
        toast("Folder deleted.");
        if (st.view.mailbox === b.id || subs.some((x) => x.id === st.view.mailbox)) ctx.showView({ mailbox: null });
        await ctx.reload();
      },
    });
  }

  // ---- drawing ----

  function toggle(set, key, id) {
    if (set.has(id)) set.delete(id); else set.add(id);
    savePref(key, [...set]);
    draw();
  }

  function accountBlock(a) {
    const boxes = st.mailboxes.filter((m) => m.account_id === a.id);
    const isCollapsed = collapsed.has(a.id);
    const unread = boxes.reduce((n, m) => n + m.unseen, 0);
    const problem = a.last_sync_error || a.pending_changes_error;
    const more = iconButton("dots-vertical", `Actions for ${a.name}`, (e) => menu(e.currentTarget, accountItems(a), { align: "end" }), { cls: "ghost small" });
    const head = h("div", { class: "account-head" },
      h("button", { type: "button", class: "ghost small toggle", "aria-expanded": String(!isCollapsed),
        title: isCollapsed ? `Show the folders of ${a.name}` : `Hide the folders of ${a.name}`,
        onclick: () => toggle(collapsed, COLLAPSED, a.id) },
      icon(isCollapsed ? "chevron-right" : "chevron-down", { size: 18 }),
      h("span", { class: "account-name", title: a.email }, a.name),
      isCollapsed && unread ? h("span", { class: "count" }, String(unread)) : null,
      problem ? icon("alert-circle-outline", { size: 16, cls: "bad-text", label: "Sync problem" }) : null),
      iconButton("sync", `Sync ${a.name} now`, () => syncNow(a).catch((e) => toast(e.message, "bad")), { cls: "ghost small" + (a.sync_requested ? " spinning" : "") }),
      more);
    onContext(head, () => accountItems(a));

    const rows = [];
    if (!isCollapsed) {
      const tree = folderTree(boxes);
      const hidden = new Set();
      tree.forEach(({ box, depth }, i) => {
        const parentHidden = box.delimiter && [...hidden].some((n) => box.name.startsWith(n + box.delimiter));
        if (parentHidden) return;
        const hasKids = tree[i + 1] && tree[i + 1].depth > depth;
        const folded = hasKids && collapsedFolders.has(box.id);
        if (folded) hidden.add(box.name);
        const twisty = hasKids ? h("span", { class: "twisty", role: "button", tabindex: "-1",
          title: folded ? "Show subfolders" : "Hide subfolders",
          onclick: (e) => { e.stopPropagation(); toggle(collapsedFolders, COLLAPSED_FOLDERS, box.id); } },
        icon(folded ? "chevron-right" : "chevron-down", { size: 16 })) : h("span", { class: "twisty" });
        let btn;
        btn = entry({ view: { mailbox: box.id }, label: folderLabel(box), iconName: ROLE_ICON[box.role] || "folder-outline",
          unread: box.unseen, depth, twisty, title: box.local ? "Copies of messages sent from MailDaemon" : folderPath(box),
          items: () => folderItems(a, box, btn) });
        rows.push(btn);
      });
    }
    return h("div", { class: "account" + (isCollapsed ? " collapsed" : "") }, head,
      isCollapsed && !problem ? null : syncStatus(a), rows);
  }

  function draw() {
    const totalUnread = st.mailboxes.reduce((n, m) => n + m.unseen, 0);
    const tags = st.tags.slice(0, 30);
    el.replaceChildren(
      h("div", { class: "side-actions" },
        h("button", { class: "primary grow", onclick: () => ctx.compose({}), disabled: !st.accounts.length },
          icon("email-edit-outline"), "Compose"),
        iconButton("creation", st.ai.available ? "Ask AI about your mail" : `Ask AI: ${st.ai.reason}`, () => ctx.ask({}),
          { disabled: !st.accounts.length }),
        iconButton("lightning-bolt-outline", "Rules: sort mail automatically", () => ctx.rules({}), { disabled: !st.accounts.length })),
      h("nav", { class: "folders", "aria-label": "Folders" },
        st.accounts.length ? entry({ view: { mailbox: "" }, label: "All mail", iconName: "email-multiple-outline", unread: totalUnread,
          title: "Every folder of every account" }) : null,
        st.accounts.map(accountBlock),
        tags.length ? h("div", { class: "account tags-block" },
          h("div", { class: "side-head" }, icon("tag-multiple-outline", { size: 16 }), "Tags"),
          tags.map((t) => entry({ view: { mailbox: "", tag: t.tag }, label: t.tag, iconName: "tag-outline",
            title: `${plural(t.count, "message")} tagged “${t.tag}”` }))) : null),
      h("button", { class: "block ghost", onclick: () => ctx.editAccount(null) }, icon("email-plus-outline"), "Add account"));
  }

  onContext(el, (e) => paneItems(e));
  return { el, draw, syncNow };
}
