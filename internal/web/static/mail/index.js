// The mail view: folder pane, message list and reading pane side by side,
// with columns the user can resize. The modules share one context (ctx)
// with the state and the actions that cross panes.
import { h, api, toast } from "../lib.js";
import { splitter } from "../ui.js";
import { folderLabel } from "./util.js";
import { sidebar } from "./sidebar.js";
import { messageList } from "./list.js";
import { reader } from "./reader.js";
import { messageActions } from "./actions.js";
import { composer } from "./compose.js";
import { accountEditor } from "./accounts.js";
import { assistant } from "./ai.js";
import { ruleManager } from "./rules.js";

export async function mailView(main) {
  const st = {
    accounts: [], mailboxes: [], tags: [], messages: [], total: 0,
    view: { mailbox: null, tag: "", account: "" }, open: null, timer: null,
    providers: { microsoft: false }, ai: { available: false, reason: "", model: "", permissions: {} },
  };
  const ctx = { st };
  ctx.account = (id) => st.accounts.find((a) => a.id === id);
  ctx.mailbox = (id) => st.mailboxes.find((b) => b.id === id);

  ctx.actions = messageActions(ctx);
  const side = sidebar(ctx);
  const list = messageList(ctx);
  const read = reader(ctx);
  const writer = composer(ctx);
  const accounts = accountEditor(ctx);
  const ai = assistant(ctx);
  const rules = ruleManager(ctx);

  const layout = h("div", { class: "mail" });
  // On phones the folder pane is a drawer over the list.
  const backdrop = h("div", { class: "side-backdrop", "aria-hidden": "true", onclick: () => ctx.toggleFolders(false) });
  layout.append(backdrop, side.el,
    Object.assign(splitter(layout, "--side-w", "md-side-w", { min: 180, max: 480, initial: 250, label: "Resize the folder pane" }), { className: "splitter split-side" }),
    list.el,
    Object.assign(splitter(layout, "--list-w", "md-list-w", { min: 280, max: 900, initial: 380, label: "Resize the message list" }), { className: "splitter split-list" }),
    read.el);
  main.classList.add("wide");
  main.append(layout);
  const report = (e) => toast(e.message, "bad");

  ctx.toggleFolders = (open = !layout.classList.contains("folders-open")) => {
    layout.classList.toggle("folders-open", open);
    if (open) side.el.querySelector(".folder.active, .folder")?.focus({ preventScroll: true });
  };
  layout.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && layout.classList.contains("folders-open")) ctx.toggleFolders(false);
  });

  // viewTitle names what the list shows.
  ctx.viewTitle = () => {
    const v = st.view;
    if (v.tag) return `Tag: ${v.tag}`;
    const box = v.mailbox && ctx.mailbox(v.mailbox);
    if (box) {
      const acc = ctx.account(box.account_id);
      return st.accounts.length > 1 && acc ? `${folderLabel(box)} · ${acc.name}` : folderLabel(box);
    }
    const acc = v.account && ctx.account(v.account);
    return acc ? `All mail · ${acc.name}` : "All mail";
  };

  // ---- loading ----

  async function loadSidebar() {
    [st.accounts, st.mailboxes, st.tags] = await Promise.all([
      api("GET", "/mail/accounts"), api("GET", "/mail/mailboxes"), api("GET", "/mail/tags").catch(() => [])]);
    if (st.view.mailbox === null) {
      const inbox = st.mailboxes.find((m) => m.role === "inbox");
      st.view.mailbox = inbox ? inbox.id : "";
    } else if (st.view.mailbox && !ctx.mailbox(st.view.mailbox)) {
      st.view.mailbox = ""; // the folder was deleted
    }
    side.draw();
    // Changes being applied on the server: show their progress soon.
    if (st.accounts.some((a) => a.pending_changes && a.changes_due_soon)) ctx.poll(3000);
  }

  // reload refreshes folders and the list, keeping the scroll position.
  ctx.reload = async () => {
    await loadSidebar();
    await list.load(true);
  };

  // poll refreshes in the background without disturbing the reader.
  ctx.poll = (delay = 30000) => {
    clearTimeout(st.timer);
    st.timer = setTimeout(async () => {
      if (!main.isConnected) return;
      try {
        const before = JSON.stringify(st.mailboxes.map((m) => [m.id, m.total, m.unseen]));
        await loadSidebar();
        if (JSON.stringify(st.mailboxes.map((m) => [m.id, m.total, m.unseen])) !== before) await list.load(true);
      } catch { /* try again next time */ }
      ctx.poll(st.accounts.some((a) => a.pending_changes && a.changes_due_soon) ? 3000
        : st.accounts.some((a) => a.sync_requested) ? 5000 : 30000);
    }, delay);
  };

  // showView switches to a folder ({mailbox}), all mail (mailbox "") or a
  // tag; mailbox null means the default (the first inbox).
  ctx.showView = (view) => {
    st.view = { mailbox: view.mailbox ?? null, tag: view.tag || "", account: view.account || "" };
    if (st.view.mailbox === null) {
      const inbox = st.mailboxes.find((m) => m.role === "inbox");
      st.view.mailbox = inbox ? inbox.id : "";
    }
    list.resetSearch();
    list.clearSelection();
    ctx.toggleFolders(false);
    side.draw();
    list.load().catch(report);
  };

  // ---- reading ----

  ctx.openMessage = async (id) => {
    const m = await api("GET", `/mail/messages/${id}`).catch((e) => { report(e); return null; });
    if (!m) return;
    st.open = m;
    layout.classList.add("reading");
    if (!m.seen) {
      api("PATCH", `/mail/messages/${id}`, { seen: true }).catch(() => {});
      m.seen = true;
      const row = st.messages.find((x) => x.id === id);
      if (row) row.seen = true;
      const mb = ctx.mailbox(m.mailbox_id);
      if (mb && mb.unseen > 0) mb.unseen--;
      side.draw();
    }
    list.draw();
    read.draw(m);
  };

  ctx.closeReader = () => {
    st.open = null;
    layout.classList.remove("reading");
    read.empty();
    list.draw();
  };

  // changed runs after an action: the list and folders are reloaded, and the
  // open message is redrawn, or closed if it left the view.
  ctx.changed = async (target, action) => {
    const gone = ["move", "delete", "spam", "not_spam"].includes(action.type);
    if (gone || target.filter) list.clearSelection();
    const touched = st.open && (target.filter || target.ids.includes(st.open.id));
    if (touched && gone) ctx.closeReader();
    await ctx.reload();
    if (touched && !gone) {
      const m = await api("GET", `/mail/messages/${st.open.id}`).catch(() => null);
      if (m && st.open && m.id === st.open.id) { st.open = m; read.draw(m); }
    }
  };

  // ---- other panes and dialogs ----

  ctx.compose = (draft) => writer.compose(draft);
  ctx.reply = (m, all) => writer.reply(m, all).catch(report);
  ctx.forward = (m) => writer.forward(m).catch(report);
  ctx.editAccount = (a) => accounts.accountDialog(a);
  ctx.ask = (opts) => ai.ask(opts).catch(report);
  ctx.rules = (opts) => rules.open(opts).catch(report);

  [st.providers, st.ai] = await Promise.all([
    api("GET", "/mail/providers").catch(() => ({ microsoft: false })),
    api("GET", "/ai/status").catch(() => ({ available: false, reason: "AI status could not be loaded.", model: "", permissions: {} })),
  ]);
  await loadSidebar();
  await list.load();
  ctx.poll();
}
