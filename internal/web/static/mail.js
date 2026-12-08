// Mail: accounts, folders, message list, reader and compose.
// HTML mail is shown sanitized in a sandboxed frame without scripts, with
// remote content blocked until the user allows it (see bodyView).
import {
  h, api, apiStream, streamText, ApiError, toast, field, bindForm, formError, openDialog, confirmAction,
  fmtDateTime, fmtAgo,
} from "./lib.js";
import { renderMarkdown, looksLikeMarkdown } from "./markdown.js";

const badge = (text, kind = "") => h("span", { class: "badge " + kind }, text);

export function fmtSize(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10240 ? 1 : 0)} KB`;
  return `${(n / 1048576).toFixed(1)} MB`;
}

const fmtShort = (s) => {
  const d = new Date(s);
  const now = new Date();
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  if (d.getFullYear() === now.getFullYear()) return d.toLocaleDateString(undefined, { day: "numeric", month: "short" });
  return d.toLocaleDateString(undefined, { dateStyle: "medium" });
};

function loadCollapsed() {
  try { return JSON.parse(localStorage.getItem("md-collapsed-accounts") || "[]"); } catch { return []; }
}

const ROLE_ORDER = { inbox: 0, drafts: 1, sent: 2, archive: 3, junk: 4, trash: 5, "": 6 };

const LIST_PREFS = "md-list-prefs";

// The list's sort order and "show" filter are remembered in this browser.
function loadListPrefs() {
  const prefs = { show: "", sort: "date-desc", from: "", since: "", until: "" };
  try {
    const saved = JSON.parse(localStorage.getItem(LIST_PREFS) || "{}");
    if (/^(date|from|subject|size)-(asc|desc)$/.test(saved.sort)) prefs.sort = saved.sort;
    if (["", "unread", "read", "attachments"].includes(saved.show)) prefs.show = saved.show;
  } catch { /* defaults */ }
  return prefs;
}

function saveListPrefs(f) {
  try { localStorage.setItem(LIST_PREFS, JSON.stringify({ sort: f.sort, show: f.show })); } catch { /* per-session only */ }
}

export async function mailView(main) {
  const st = {
    accounts: [], mailboxes: [], mailbox: null, q: "",
    messages: [], next: "", open: null, timer: null, providers: { microsoft: false },
    ai: { available: false, reason: "", model: "" }, aiModels: null, aiHistory: [],
    collapsed: new Set(loadCollapsed()),
    allowRemote: new Set(), // messages whose remote images the user allowed, until the page reloads
    total: 0,
    filter: loadListPrefs(), // show, sort, from, since, until
    sel: new Set(), // selected message ids
    selAll: false,  // every message matching the filter is selected, loaded or not
    lastClicked: -1,
  };
  const sidebar = h("aside", { class: "mail-side", "aria-label": "Folders" });
  const listPane = h("section", { class: "mail-list", "aria-label": "Messages" });
  const reader = h("section", { class: "mail-reader", "aria-label": "Message" });
  const layout = h("div", { class: "mail" }, sidebar, listPane, reader);
  main.classList.add("wide");
  main.append(layout);

  async function loadSidebar() {
    [st.accounts, st.mailboxes] = await Promise.all([api("GET", "/mail/accounts"), api("GET", "/mail/mailboxes")]);
    selectDefault();
    drawSidebar();
  }

  function selectDefault() {
    if (st.mailbox === null) {
      const inbox = st.mailboxes.find((m) => m.role === "inbox");
      st.mailbox = inbox ? inbox.id : "";
    }
  }

  // ---- sidebar ----

  function syncStatus(a) {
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

  function folderLink(id, name, unread, title) {
    return h("button", {
      type: "button", class: "folder" + (st.mailbox === id ? " active" : ""), title: title || name,
      "aria-current": st.mailbox === id ? "true" : null,
      onclick: () => { st.mailbox = id; st.q = ""; search.value = ""; clearSelection(); drawSidebar(); loadList(); },
    }, h("span", { class: "folder-name" }, name), unread ? h("span", { class: "count" }, String(unread)) : null);
  }

  function drawSidebar() {
    const totalUnread = st.mailboxes.reduce((n, m) => n + m.unseen, 0);
    sidebar.replaceChildren(
      h("button", { class: "primary block", onclick: () => compose({}), disabled: !st.accounts.length }, "Compose"),
      st.accounts.length ? h("button", { class: "block", onclick: askDialog,
        title: st.ai.available ? "Ask questions about your mail" : st.ai.reason }, "Ask AI") : null,
      h("nav", { class: "folders" },
        st.accounts.length ? folderLink("", "All mail", totalUnread, "Every folder of every account") : null,
        st.accounts.map((a) => {
          const boxes = st.mailboxes.filter((m) => m.account_id === a.id);
          const collapsed = st.collapsed.has(a.id);
          const unread = boxes.reduce((n, m) => n + m.unseen, 0);
          const status = syncStatus(a);
          const problem = a.last_sync_error || a.pending_changes_error;
          return h("div", { class: "account" + (collapsed ? " collapsed" : "") },
            h("div", { class: "account-head" },
              h("button", { class: "ghost small toggle", "aria-expanded": collapsed ? "false" : "true",
                title: collapsed ? `Show the folders of ${a.name}` : `Hide the folders of ${a.name}`,
                onclick: () => toggleAccount(a.id) },
                h("span", { class: "chevron", "aria-hidden": "true" }, collapsed ? "▸" : "▾"),
                h("span", { class: "account-name", title: a.email }, a.name),
                collapsed && unread ? h("span", { class: "count" }, String(unread)) : null),
              h("button", { class: "ghost small", title: "Download new mail now", onclick: () => syncNow(a) }, "Sync"),
              h("button", { class: "ghost small", title: "Edit account settings", onclick: () => accountDialog(a) }, "Edit")),
            collapsed && !problem ? null : status,
            collapsed ? null : boxes
              .sort((x, y) => (ROLE_ORDER[x.role] ?? 6) - (ROLE_ORDER[y.role] ?? 6) || x.name.localeCompare(y.name))
              .map((m) => folderLink(m.id, m.role === "inbox" ? "Inbox" : m.name, m.unseen,
                m.local ? "Copies of messages sent from MailDaemon" : m.name)));
        })),
      h("button", { class: "block", onclick: () => accountDialog(null) }, "Add account"));
  }

  async function syncNow(a) {
    await api("POST", `/mail/accounts/${a.id}/sync`);
    a.sync_requested = true;
    drawSidebar();
    toast(`Checking ${a.name} for new mail…`);
    poll(5000);
  }

  // Refresh folders and the list in the background, without disturbing the reader.
  function poll(delay = 30000) {
    clearTimeout(st.timer);
    st.timer = setTimeout(async () => {
      if (!main.isConnected) return;
      try {
        const before = JSON.stringify(st.mailboxes.map((m) => [m.id, m.total]));
        await loadSidebar();
        if (JSON.stringify(st.mailboxes.map((m) => [m.id, m.total])) !== before) await loadList(true);
      } catch { /* try again next time */ }
      poll(st.accounts.some((a) => a.sync_requested) ? 5000 : 30000);
    }, delay);
  }

  // ---- message list: search, filters, sort, selection ----

  const SORTS = [
    ["date-desc", "Newest first"], ["date-asc", "Oldest first"],
    ["from-asc", "Sender A–Z"], ["from-desc", "Sender Z–A"],
    ["subject-asc", "Subject A–Z"], ["subject-desc", "Subject Z–A"],
    ["size-desc", "Largest first"], ["size-asc", "Smallest first"],
  ];
  const SHOWS = [["", "All messages"], ["unread", "Unread"], ["read", "Read"], ["attachments", "With attachments"]];

  const search = h("input", { type: "search", placeholder: "Search subject, sender or text", "aria-label": "Search mail" });
  let searchTimer;
  search.addEventListener("input", () => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => { st.q = search.value.trim(); clearSelection(); loadList(); }, 300);
  });
  const toolbar = h("div", { class: "list-bar" });
  const filterRow = h("div", { class: "list-filters" });
  const rows = h("div", { class: "rows", role: "list" });
  const more = h("div", { class: "more" });

  // listQuery is the current folder, search and filters as query parameters
  // (also used to select every matching message for a bulk action).
  function listQuery() {
    const f = st.filter;
    const [sort, order] = f.sort.split("-");
    const q = { mailbox: st.mailbox || "", q: st.q, sort, order };
    if (f.show === "unread") q.unread = "1";
    if (f.show === "read") q.unread = "0";
    if (f.show === "attachments") q.attachments = "1";
    if (f.from) q.from = f.from;
    if (f.since) q.since = f.since;
    if (f.until) q.until = f.until;
    return q;
  }
  const filtering = () => !!(st.q || st.filter.show || st.filter.from || st.filter.since || st.filter.until);

  async function loadList(keep = false) {
    const r = await api("GET", `/mail/messages?${new URLSearchParams(listQuery())}`);
    st.messages = r.messages;
    st.next = r.next;
    st.total = r.total ?? r.messages.length;
    const visible = new Set(st.messages.map((m) => m.id));
    if (!st.selAll) st.sel = new Set([...st.sel].filter((id) => visible.has(id)));
    if (!keep) rows.scrollTop = 0;
    drawList();
  }

  async function loadMore() {
    const r = await api("GET", `/mail/messages?${new URLSearchParams({ ...listQuery(), after: st.next })}`);
    st.messages = st.messages.concat(r.messages);
    st.next = r.next;
    if (st.selAll) r.messages.forEach((m) => st.sel.add(m.id));
    drawList();
  }

  function setFilter(changes) {
    Object.assign(st.filter, changes);
    saveListPrefs(st.filter);
    clearSelection();
    loadList().catch((err) => toast(err.message, "bad"));
  }

  function clearSelection() {
    st.sel.clear();
    st.selAll = false;
    st.lastClicked = -1;
  }

  const selectedCount = () => (st.selAll ? st.total : st.sel.size);

  function drawToolbar() {
    const n = selectedCount();
    const allLoaded = st.messages.length > 0 && st.messages.every((m) => st.sel.has(m.id));
    const box = h("input", { type: "checkbox", class: "select-all", "aria-label": n ? "Clear the selection" : "Select all loaded messages",
      title: n ? "Clear the selection" : "Select all loaded messages", checked: n > 0 });
    box.indeterminate = n > 0 && !allLoaded;
    box.addEventListener("change", () => {
      if (n) clearSelection();
      else st.messages.forEach((m) => st.sel.add(m.id));
      drawList();
    });

    if (!n) {
      const sel = (label, value, options, onchange) => {
        const el = h("select", { class: "small-select", "aria-label": label, title: label },
          options.map(([v, l]) => h("option", { value: v }, l)));
        el.value = value;
        el.addEventListener("change", () => onchange(el.value));
        return el;
      };
      const extra = !!(st.filter.from || st.filter.since || st.filter.until);
      toolbar.replaceChildren(box,
        sel("Show", st.filter.show, SHOWS, (v) => setFilter({ show: v })),
        sel("Sort", st.filter.sort, SORTS, (v) => setFilter({ sort: v })),
        h("button", { type: "button", class: "small" + (extra || st.filtersOpen ? " active" : ""), "aria-expanded": st.filtersOpen ? "true" : "false",
          onclick: () => { st.filtersOpen = !st.filtersOpen; drawList(); } }, extra ? "Filters •" : "Filters"),
        h("span", { class: "list-count muted small" }, `${st.total.toLocaleString()} ${st.total === 1 ? "message" : "messages"}`));
    } else {
      const ids = () => (st.selAll ? null : [...st.sel]);
      toolbar.replaceChildren(...[box,
        h("span", { class: "sel-count" }, `${n.toLocaleString()} selected`),
        h("button", { type: "button", class: "small", onclick: () => bulk("seen") }, "Mark read"),
        h("button", { type: "button", class: "small", onclick: () => bulk("unseen") }, "Mark unread"),
        bulkMove(ids()),
        h("button", { type: "button", class: "small danger", onclick: bulkDelete }, "Delete"),
        allLoaded && !st.selAll && st.total > st.messages.length
          ? h("button", { type: "button", class: "small link-btn", onclick: () => { st.selAll = true; drawList(); } },
            `Select all ${st.total.toLocaleString()}`)
          : null].filter(Boolean));
    }

    if (st.filtersOpen && !n) {
      const date = (label, key) => {
        const el = h("input", { type: "date", value: st.filter[key], "aria-label": label });
        el.addEventListener("change", () => setFilter({ [key]: el.value }));
        return h("label", { class: "inline-field" }, label, el);
      };
      const from = h("input", { type: "search", value: st.filter.from, placeholder: "Name or address", "aria-label": "From" });
      let t;
      from.addEventListener("input", () => { clearTimeout(t); t = setTimeout(() => setFilter({ from: from.value.trim() }), 400); });
      filterRow.hidden = false;
      filterRow.replaceChildren(h("label", { class: "inline-field" }, "From", from), date("Since", "since"), date("Until", "until"),
        h("button", { type: "button", class: "small ghost", onclick: () => { st.filtersOpen = false; setFilter({ show: "", from: "", since: "", until: "" }); } },
          "Clear filters"));
    } else {
      filterRow.hidden = true;
    }
  }

  // Escape clears the selection (when no dialog is open).
  const onKey = (e) => {
    if (!main.isConnected) { document.removeEventListener("keydown", onKey); return; }
    if (e.key === "Escape" && selectedCount() && !document.querySelector("dialog[open]")) { clearSelection(); drawList(); }
  };
  document.addEventListener("keydown", onKey);

  function onRowCheck(e, m, index) {
    if (st.selAll) { st.selAll = false; }
    const on = e.target.checked;
    if (e.shiftKey && st.lastClicked >= 0) {
      const [a, b] = [Math.min(st.lastClicked, index), Math.max(st.lastClicked, index)];
      st.messages.slice(a, b + 1).forEach((x) => (on ? st.sel.add(x.id) : st.sel.delete(x.id)));
    } else if (on) st.sel.add(m.id);
    else st.sel.delete(m.id);
    st.lastClicked = index;
    drawList();
  }

  function drawList() {
    if (!st.accounts.length) {
      listPane.replaceChildren(h("div", { class: "empty" },
        h("h2", null, "Add your first mail account"),
        h("p", null, "MailDaemon downloads mail from your existing accounts over IMAP or POP3 and sends through their SMTP server. Nothing is deleted on the server."),
        h("button", { class: "primary", onclick: () => accountDialog(null) }, "Add account")));
      reader.replaceChildren();
      layout.classList.remove("reading");
      return;
    }
    if (!listPane.contains(search)) {
      listPane.replaceChildren(h("div", { class: "list-tools" }, search, toolbar, filterRow), rows, more);
    }
    drawToolbar();
    const selecting = selectedCount() > 0;
    rows.classList.toggle("selecting", selecting);
    rows.replaceChildren(...(st.messages.length ? st.messages.map((m, i) => {
      const checked = st.selAll || st.sel.has(m.id);
      const box = h("input", { type: "checkbox", checked, "aria-label": `Select “${m.subject || "(no subject)"}”` });
      box.addEventListener("click", (e) => onRowCheck(e, m, i));
      return h("div", { role: "listitem",
        class: "row" + (m.seen ? "" : " unseen") + (st.open && st.open.id === m.id ? " active" : "") + (checked ? " checked" : "") },
        h("label", { class: "row-check", title: "Select (Shift-click selects a range)" }, box),
        h("button", { type: "button", class: "row-open", onclick: (e) => {
          if (selecting && !e.ctrlKey && !e.metaKey) { box.checked = !box.checked; onRowCheck({ target: box, shiftKey: e.shiftKey }, m, i); return; }
          openMessage(m.id);
        } },
          h("div", { class: "row-top" },
            h("span", { class: "row-from" }, m.from_name || m.from_address || "(no sender)"),
            h("span", { class: "row-date" }, st.filter.sort.startsWith("size") ? fmtSize(m.size) : fmtShort(m.date))),
          h("div", { class: "row-subject" }, m.subject || "(no subject)", m.has_attachments ? badge("Attachment") : null),
          h("div", { class: "row-snippet" }, m.snippet)));
    }) : [h("p", { class: "muted empty-list" },
        filtering() ? "No messages match the search or filters." : "No messages in this folder yet.")]));
    more.replaceChildren(st.next ? h("button", { class: "block", onclick: loadMore }, "Load more messages") : "");
  }

  // ---- bulk actions ----

  function bulkTarget() {
    return st.selAll ? { filter: listQuery() } : { ids: [...st.sel] };
  }

  async function bulk(action, extra = {}, verb) {
    const n = selectedCount();
    const r = await api("POST", "/mail/messages/bulk", { ...bulkTarget(), action, ...extra });
    const done = verb || { seen: "marked as read", unseen: "marked as unread" }[action];
    let msg = `${r.done.toLocaleString()} of ${n.toLocaleString()} ${n === 1 ? "message" : "messages"} ${done}.`;
    if (r.failed.length) msg += ` ${r.failed.length} could not be changed: ${r.failed[0].reason}`;
    toast(msg, r.failed.length ? "bad" : "ok");
    const affected = new Set(st.selAll ? st.messages.map((m) => m.id) : st.sel);
    if (st.open && affected.has(st.open.id) && (action === "move" || action === "delete")) {
      st.open = null;
      layout.classList.remove("reading");
      reader.replaceChildren(h("p", { class: "muted empty-list" }, "Select a message to read it."));
    }
    clearSelection();
    await Promise.all([loadList(true), loadSidebar()]);
  }

  function bulkMove(ids) {
    // Folders on the server of the accounts the selection comes from.
    const accounts = new Set(ids ? st.messages.filter((m) => st.sel.has(m.id)).map((m) => m.account_id) : st.accounts.map((a) => a.id));
    const groups = st.accounts.filter((a) => accounts.has(a.id) && a.in_protocol === "imap").map((a) => [a,
      st.mailboxes.filter((x) => x.account_id === a.id && !x.local)
        .sort((x, y) => (ROLE_ORDER[x.role] ?? 6) - (ROLE_ORDER[y.role] ?? 6) || x.name.localeCompare(y.name))]).filter(([, b]) => b.length);
    if (!groups.length) return null;
    const sel = h("select", { class: "small-select", "aria-label": "Move selected messages to folder" },
      h("option", { value: "" }, "Move to…"),
      groups.map(([a, boxes]) => h("optgroup", { label: a.name },
        boxes.map((x) => h("option", { value: x.id }, x.role === "inbox" ? "Inbox" : x.name)))));
    sel.addEventListener("change", async () => {
      const target = st.mailboxes.find((x) => x.id === sel.value);
      if (!target) return;
      sel.disabled = true;
      try {
        await bulk("move", { mailbox_id: target.id }, `moved to “${target.role === "inbox" ? "Inbox" : target.name}”`);
      } catch (err) {
        toast(err.message, "bad");
        sel.disabled = false;
        sel.value = "";
      }
    });
    return sel;
  }

  function bulkDelete() {
    const n = selectedCount();
    const what = `${n.toLocaleString()} ${n === 1 ? "message" : "messages"}`;
    openDialog(`Delete ${what}?`, (close) => {
      const run = async (e, from) => {
        e.target.disabled = true;
        try {
          await bulk("delete", { from }, from === "server" ? "deleted here and queued for deletion on the server" : "deleted from MailDaemon");
          close();
        } catch (err) { e.target.disabled = false; toast(err.message, "bad"); }
      };
      return h("div", null,
        h("div", { class: "choice" },
          h("div", null, h("button", { type: "button", onclick: (e) => run(e, "maildaemon") }, "Delete from MailDaemon only"),
            h("p", { class: "muted small" }, "The messages stay on the mail server and will not be downloaded again.")),
          h("div", null, h("button", { type: "button", class: "danger solid", onclick: (e) => run(e, "server") }, "Delete from MailDaemon and the server"),
            h("p", { class: "muted small" }, "Permanently deletes them on their mail servers. This cannot be undone. Messages that exist only in MailDaemon are skipped and reported."))),
        h("div", { class: "form-actions" }, h("button", { type: "button", onclick: close }, "Cancel")));
    });
  }

  // ---- reader ----

  async function openMessage(id) {
    const m = await api("GET", `/mail/messages/${id}`);
    st.open = m;
    layout.classList.add("reading");
    if (!m.seen) {
      api("PATCH", `/mail/messages/${id}`, { seen: true }).catch(() => {});
      m.seen = true;
      const row = st.messages.find((x) => x.id === id);
      if (row) row.seen = true;
      const mb = st.mailboxes.find((x) => x.id === m.mailbox_id);
      if (mb && mb.unseen > 0) mb.unseen--;
      drawSidebar();
    }
    drawList();
    drawReader(m);
  }

  // ---- attachment viewer ----

  // openViewer shows attachments inside MailDaemon: images and text as they
  // are, PDFs in the browser's PDF viewer. Nothing is saved: the server
  // marks the content inline and not to be stored, and the browser keeps it
  // in memory only. Arrow keys move between the viewable attachments.
  function openViewer(list, start, kinds) {
    let index = Math.max(0, list.findIndex((x) => x.id === start.id));
    openDialog("Attachment", (close) => {
      const title = h("span", { class: "viewer-title" });
      const counter = h("span", { class: "muted small" });
      const stage = h("div", { class: "viewer-stage" });
      const prev = h("button", { type: "button", class: "small", "aria-label": "Previous attachment", onclick: () => go(-1) }, "←");
      const next = h("button", { type: "button", class: "small", "aria-label": "Next attachment", onclick: () => go(1) }, "→");
      const download = h("a", { class: "btn small", download: "" }, "Download");

      function show() {
        const p = list[index];
        const url = `/api/v1/mail/parts/${p.id}/view`;
        title.textContent = p.filename || `Part ${p.path}`;
        counter.textContent = list.length > 1 ? `${index + 1} of ${list.length}` : "";
        prev.hidden = next.hidden = list.length < 2;
        download.href = `/api/v1/mail/parts/${p.id}/content`;
        const kind = kinds[p.id];
        stage.classList.remove("actual");
        if (kind === "image") {
          const img = h("img", { src: url, alt: p.filename || "Attached image", class: "fit" });
          img.addEventListener("click", () => stage.classList.toggle("actual", img.classList.toggle("fit") === false));
          img.title = "Click to switch between fit to window and actual size";
          img.addEventListener("error", () => stage.replaceChildren(h("p", { class: "result bad" }, "This image cannot be shown. Download it instead.")));
          stage.replaceChildren(img);
        } else if (kind === "pdf") {
          stage.replaceChildren(h("iframe", { src: url, title: p.filename || "PDF document", class: "viewer-frame" }));
        } else {
          stage.replaceChildren(h("iframe", { src: url, title: p.filename || "Text", class: "viewer-frame text", sandbox: "" }));
        }
      }
      function go(d) { index = (index + d + list.length) % list.length; show(); }
      const keys = (e) => {
        if (e.target.closest && e.target.closest("input, textarea")) return;
        if (e.key === "ArrowLeft" && list.length > 1) { e.preventDefault(); go(-1); }
        if (e.key === "ArrowRight" && list.length > 1) { e.preventDefault(); go(1); }
      };
      setTimeout(() => {
        const dlg = stage.closest("dialog");
        dlg.addEventListener("keydown", keys);
        dlg.querySelector(".dialog-head h2").replaceChildren(title, " ", counter);
      }, 0);
      show();
      return h("div", { class: "viewer" },
        stage,
        h("div", { class: "viewer-tools" }, prev, next, h("span", { class: "grow" }), download,
          h("button", { type: "button", class: "small", onclick: close }, "Close")));
    }, "viewer");
  }

  // ---- message body: HTML, Markdown or plain text ----

  // bodyView shows the message in the best available form, with a switch to
  // the others. HTML is shown in a sandboxed frame without scripts; remote
  // images and style sheets load only after the user allows them, and then
  // through MailDaemon's proxy.
  function bodyView(m) {
    const view = m.view || { format: "text" };
    const text = m.text_body || "";
    const markdown = view.format === "markdown" || (view.format === "text" && looksLikeMarkdown(text));
    const modes = [];
    if (view.format === "html") modes.push(["html", "HTML"]);
    if (markdown) modes.push(["markdown", "Formatted"]);
    modes.push(["text", "Plain text"]);
    let mode = modes[0][0];
    const box = h("div", { class: "mail-view" });

    function banner() {
      const allowed = st.allowRemote.has(m.id);
      const trackers = view.trackers ? ` ${view.trackers} tracking pixel${view.trackers > 1 ? "s were" : " was"} removed.` : "";
      if (!view.remote) {
        return trackers ? h("p", { class: "privacy-note" }, `Scripts are blocked.${trackers}`) : null;
      }
      if (allowed) {
        return h("p", { class: "privacy-note" },
          `Remote images and styles are shown through MailDaemon, so the sender cannot see your IP address, browser or device. Scripts are blocked.${trackers}`);
      }
      return h("div", { class: "banner remote-banner", role: "region", "aria-label": "Remote content" },
        h("div", null,
          h("strong", null, `Remote images and styles are blocked (${view.remote}).`),
          h("p", null, `Loading them can tell the sender that you opened this message. If you allow them, they are fetched through MailDaemon, which hides your IP address, browser and device. Scripts stay blocked.${trackers}`)),
        h("button", { type: "button", class: "small primary", onclick: () => { st.allowRemote.add(m.id); draw(); } },
          "Show remote images and styles"));
    }

    function htmlFrame() {
      const src = `/api/v1/mail/messages/${m.id}/html` + (st.allowRemote.has(m.id) ? "?external=1" : "");
      const frame = h("iframe", { class: "mail-html", src, title: "Message content", referrerpolicy: "no-referrer",
        sandbox: "allow-same-origin allow-popups allow-popups-to-escape-sandbox" });
      // The frame is made exactly as tall as the message (the message cannot
      // scroll on its own), so the reader pane has the only scrollbar.
      frame.addEventListener("load", () => {
        let doc, win;
        try { doc = frame.contentDocument; win = frame.contentWindow; } catch { return; }
        if (!doc || !doc.documentElement || !doc.body) return;
        let rounds = 0;
        const fit = () => {
          const el = doc.documentElement;
          const content = Math.max(el.scrollHeight, doc.body.scrollHeight);
          const scrollbar = Math.max(0, win.innerHeight - el.clientHeight); // a horizontal scrollbar, if any
          const border = frame.offsetHeight - frame.clientHeight;
          const want = Math.max(80, Math.ceil(content + scrollbar + border));
          // Stop if the message keeps growing with the frame.
          if (Math.abs(want - frame.offsetHeight) > 1 && rounds++ < 50) frame.style.height = want + "px";
        };
        fit();
        try {
          const ro = new ResizeObserver(fit);
          ro.observe(doc.body);
          ro.observe(doc.documentElement);
        } catch { /* sized once */ }
        setTimeout(() => { rounds = 0; fit(); }, 1500); // late layout, such as fonts
      });
      return frame;
    }

    function draw() {
      const tabs = modes.length > 1 ? h("div", { class: "view-switch", role: "group", "aria-label": "Show message as" },
        modes.map(([k, label]) => h("button", { type: "button", class: "small" + (k === mode ? " active" : ""),
          "aria-pressed": k === mode ? "true" : "false", onclick: () => { mode = k; draw(); } }, label))) : null;
      let content;
      if (mode === "html") content = [banner(), htmlFrame()];
      else if (mode === "markdown") content = renderMarkdown(text);
      else content = h("pre", { class: "mail-body" }, text || "(This message has no text.)");
      box.replaceChildren(...[tabs, content].flat().filter(Boolean));
    }
    draw();
    return box;
  }

  function addrs(m, field) {
    return m.addresses?.filter((a) => a.field === field)
      .map((a) => a.name && a.address ? `${a.name} <${a.address}>` : a.name || a.address).join(", ");
  }

  function drawReader(m) {
    const rootHeaders = (m.headers || []).filter((x) => x.part_path === "");
    // Images the HTML shows inline (cid:) are part of the message, not attachments.
    const inlineImage = (p) => m.view?.format === "html" && p.content_id && p.disposition !== "attachment";
    const attachments = (m.parts || []).filter((p) => !p.multipart && p.path !== "" && !inlineImage(p) &&
      (p.disposition === "attachment" || p.filename || !p.content_type.startsWith("text/")));
    const account = st.accounts.find((a) => a.id === m.account_id);
    const folder = st.mailboxes.find((x) => x.id === m.mailbox_id);
    const line = (label, value) => value ? h("div", { class: "hdr-line" }, h("span", { class: "muted" }, label), h("span", null, value)) : null;

    reader.replaceChildren(
      h("div", { class: "reader-tools" },
        h("button", { class: "small back", onclick: () => { layout.classList.remove("reading"); st.open = null; drawList(); } }, "← Back"),
        h("button", { class: "small", onclick: () => compose(replyDraft(m, false)) }, "Reply"),
        h("button", { class: "small", onclick: () => compose(replyDraft(m, true)) }, "Reply all"),
        h("button", { class: "small", onclick: () => forward(m) }, "Forward"),
        h("button", { class: "small", onclick: async () => {
          await api("PATCH", `/mail/messages/${m.id}`, { seen: false });
          const row = st.messages.find((x) => x.id === m.id);
          if (row) row.seen = false;
          if (folder) folder.unseen++;
          drawSidebar(); drawList();
          toast(account?.in_protocol === "imap" && !folder?.local ? "Marked as unread, here and on the server." : "Marked as unread.");
        } }, "Mark unread"),
        moveControl(m, account, folder),
        st.ai.available ? h("button", { class: "small", onclick: (e) => summarize(m, e.target) }, "Summarize") : null,
        h("button", { class: "small danger", onclick: () => deleteMessage(m, account, folder) }, "Delete"),
        h("a", { class: "btn small", href: `/api/v1/mail/messages/${m.id}/raw`, download: "" }, "Download original")),
      h("article", { class: "message" },
        h("h2", { class: "msg-subject" }, m.subject || "(no subject)"),
        h("div", { class: "hdrs" },
          line("From", addrs(m, "from") || m.from_address),
          line("Reply-To", addrs(m, "reply-to")),
          line("To", addrs(m, "to")),
          line("Cc", addrs(m, "cc")),
          line("Date", fmtDateTime(m.header_date || m.date)),
          line("Folder", [account?.name, folder && (folder.role === "inbox" ? "Inbox" : folder.name)].filter(Boolean).join(" / "))),
        m.parse_errors?.length ? h("details", { class: "banner" },
          h("summary", null, `This message is malformed in ${m.parse_errors.length} place(s). Nothing was lost: the original is stored and can be downloaded.`),
          h("ul", null, m.parse_errors.map((e) => h("li", null, e)))) : null,
        h("div", { class: "ai-summary", hidden: true }),
        bodyView(m),
        attachments.length ? h("div", { class: "attachments" },
          h("h3", { class: "subhead" }, `Attachments (${attachments.length})`),
          attachments.map((p) => {
            const kind = m.viewable?.[p.id];
            const name = p.filename || `Part ${p.path}`;
            const open = () => openViewer(attachments.filter((x) => m.viewable?.[x.id]), p, m.viewable);
            return h("div", { class: "attachment" },
              kind === "image"
                ? h("button", { type: "button", class: "thumb", onclick: open, "aria-label": `View ${name}` },
                  h("img", { src: `/api/v1/mail/parts/${p.id}/view`, alt: "", loading: "lazy" }))
                : h("span", { class: "thumb file", "aria-hidden": "true" }, kind === "pdf" ? "PDF" : kind === "text" ? "TXT" : "FILE"),
              h("div", { class: "attachment-name" },
                kind ? h("button", { type: "button", class: "link cell-main", onclick: open }, name) : h("div", { class: "cell-main" }, name),
                h("div", { class: "cell-sub" }, `${p.content_type} · ${fmtSize(p.content_size)}`)),
              h("div", { class: "toolbar" },
                kind ? h("button", { type: "button", class: "small primary", onclick: open }, "Open") : null,
                h("a", { class: "btn small", href: `/api/v1/mail/parts/${p.id}/content`, download: "" }, "Download")));
          })) : null,
        h("details", { class: "details" },
          h("summary", null, `All headers (${rootHeaders.length})`),
          h("table", { class: "kv" }, h("tbody", null, rootHeaders.map((x) =>
            h("tr", null, h("th", { scope: "row" }, x.name), h("td", null, x.value)))))),
        h("details", { class: "details" },
          h("summary", null, `Structure (${(m.parts || []).length} parts, ${fmtSize(m.size)})`),
          h("table", { class: "kv" }, h("tbody", null, (m.parts || []).map((p) => h("tr", null,
            h("th", { scope: "row" }, p.path || "message"),
            h("td", null, [p.content_type, p.charset && `charset ${p.charset}`, p.transfer_encoding,
              p.disposition, p.filename, !p.multipart && fmtSize(p.content_size)].filter(Boolean).join(" · "),
              p.errors?.length ? h("div", { class: "bad-text small" }, p.errors.join("; ")) : null))))))));
  }

  // ---- collapsing accounts ----

  function toggleAccount(id) {
    if (st.collapsed.has(id)) st.collapsed.delete(id);
    else st.collapsed.add(id);
    try { localStorage.setItem("md-collapsed-accounts", JSON.stringify([...st.collapsed])); } catch { /* per-session only */ }
    drawSidebar();
  }

  // ---- AI ----

  async function modelOptions() {
    if (!st.aiModels) {
      try { st.aiModels = (await api("GET", "/ai/models")).models; } catch { st.aiModels = []; }
    }
    const list = st.aiModels.includes(st.ai.model) || !st.ai.model ? st.aiModels : [st.ai.model, ...st.aiModels];
    return list.map((m) => [m, m === st.ai.model ? `${m} (default)` : m]);
  }

  function aiNote(model) {
    return h("p", { class: "muted small" }, `Written by AI (${model}). It can be wrong; check important details in the messages.`);
  }

  async function summarize(m, btn) {
    const box = reader.querySelector(".ai-summary");
    btn.disabled = true;
    box.hidden = false;
    const status = h("p", { class: "muted small" }, "Summarizing…");
    const text = h("p", { class: "ai-text" });
    box.replaceChildren(h("h3", { class: "subhead" }, "Summary"), text, status);
    try {
      const r = await apiStream("/ai/summarize", { message_id: m.id }, streamText((t, thinking) => {
        text.textContent = t;
        status.textContent = thinking ? "The model is thinking…" : "Writing…";
      }));
      box.replaceChildren(h("h3", { class: "subhead" }, "Summary"), h("p", { class: "ai-text" }, r.summary), aiNote(r.model));
    } catch (err) {
      box.replaceChildren(h("p", { class: "result bad" }, err.message));
    } finally {
      btn.disabled = false;
    }
  }

  function aiDraftRow(sourceID, body) {
    const quote = body.value;
    const instr = h("input", { type: "text", placeholder: "Optional: what should the reply say? For example: accept, and suggest Tuesday instead", "aria-label": "Instruction for the AI draft", maxlength: "1000" });
    const out = h("span", { class: "muted small" });
    const btn = h("button", { type: "button", class: "small", onclick: async () => {
      btn.disabled = true;
      out.textContent = "Writing a draft…";
      try {
        const r = await apiStream("/ai/draft", { message_id: sourceID, instruction: instr.value }, streamText((t, thinking) => {
          if (thinking) { out.textContent = "The model is thinking…"; return; }
          body.value = t + "\n" + quote;
          out.textContent = "Writing a draft…";
        }));
        body.value = r.body + "\n" + quote;
        out.textContent = `Draft written by AI (${r.model}). Read it before sending.`;
        body.focus();
      } catch (err) {
        out.textContent = err.message;
      } finally {
        btn.disabled = false;
      }
    } }, "Draft with AI");
    return h("div", { class: "field" }, h("label", null, "AI draft"), h("div", { class: "ai-draft" }, instr, btn), out);
  }

  function askDialog() {
    if (!st.ai.available) {
      openDialog("Ask AI", (close) => h("div", null, h("p", null, st.ai.reason),
        h("div", { class: "form-actions" }, h("button", { type: "button", onclick: close }, "Close"))));
      return;
    }
    openDialog("Ask AI about your mail", (close) => {
      const history = h("div", { class: "ai-history" });
      const question = h("textarea", { name: "question", rows: "3", "aria-label": "Your question", maxlength: "2000",
        placeholder: "For example: When is the Acme invoice due? or: What did Anna ask me last week?" });
      const modelField = field({ label: "Model", name: "model", type: "select", value: st.ai.model, options: [[st.ai.model, `${st.ai.model} (default)`]] });
      modelOptions().then((opts) => {
        const sel = modelField.querySelector("select");
        const current = sel.value;
        sel.replaceChildren(...opts.map(([v, l]) => h("option", { value: v }, l)));
        sel.value = current;
      });
      const useOpen = st.open ? field({ label: `Include the open message: “${st.open.subject || "(no subject)"}”`, name: "use_open", type: "checkbox", value: true }) : null;

      const drawHistory = () => history.replaceChildren(...st.aiHistory.map((e) => h("div", { class: "ai-entry" },
        h("p", { class: "ai-q" }, e.question),
        e.pending ? [e.partial ? h("p", { class: "ai-text" }, e.partial) : null,
          h("p", { class: "muted small" }, e.partial ? "Writing…" : e.thinking ? "The model is thinking…" : "Searching your mail and asking the model…")]
        : e.error ? h("p", { class: "result bad" }, e.error) : [
          h("p", { class: "ai-text" }, e.answer),
          e.sources.length ? h("div", { class: "ai-sources" }, h("span", { class: "muted small" }, "Sources: "),
            e.sources.map((d, i) => h("button", { type: "button", class: "small", title: `${d.from_name || d.from_address}, ${fmtDateTime(d.date)}`,
              onclick: () => { close(); openMessage(d.id); } }, `[${i + 1}] ${d.subject || "(no subject)"}`))) : null,
          h("p", { class: "muted small" }, e.search === "semantic"
            ? "Messages found by meaning (semantic search) and by keywords." : "Messages found by keywords."),
          e.search_note ? h("p", { class: "small warn-text" }, e.search_note) : null,
          aiNote(e.model)])));

      const form = h("form", null, history, formError(),
        h("div", { class: "field" }, question, h("span", { class: "error" })),
        h("div", { class: "grid-2" }, modelField, useOpen || h("div")),
        h("p", { class: "muted small mb" }, "Your question and the most relevant messages are sent to your organization's AI server. Only your own mail is used."),
        h("div", { class: "form-actions" },
          st.aiHistory.length ? h("button", { type: "button", class: "ghost", onclick: () => { st.aiHistory = []; drawHistory(); } }, "Clear") : null,
          h("button", { type: "button", onclick: close }, "Close"),
          h("button", { type: "submit", class: "primary", "data-busy": "Asking…" }, "Ask")));
      question.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) form.requestSubmit(); });
      drawHistory();
      setTimeout(() => question.focus(), 0);
      return bindForm(form, async (v) => {
        const q = question.value.trim();
        if (!q) throw new ApiError({ field: "question", detail: "Type a question." });
        const entry = { question: q, pending: true };
        st.aiHistory.push(entry);
        drawHistory();
        question.value = "";
        try {
          const r = await apiStream("/ai/ask", { question: q, model: v.model, message_id: v.use_open && st.open ? st.open.id : "" },
            streamText((t, thinking) => {
              Object.assign(entry, { partial: t, thinking });
              drawHistory();
              history.lastChild?.scrollIntoView({ block: "nearest" });
            }));
          Object.assign(entry, { pending: false, answer: r.answer, sources: r.sources, model: r.model, search: r.search, search_note: r.search_note });
        } catch (err) {
          Object.assign(entry, { pending: false, error: err.message });
        }
        drawHistory();
        history.lastChild?.scrollIntoView({ block: "nearest" });
      });
    }, "wide");
  }

  // ---- delete and move ----

  function removeFromView(m) {
    st.messages = st.messages.filter((x) => x.id !== m.id);
    st.open = null;
    layout.classList.remove("reading");
    reader.replaceChildren(h("p", { class: "muted empty-list" }, "Select a message to read it."));
    drawList();
  }

  function deleteMessage(m, account, folder) {
    const onServer = account && folder && !folder.local;
    openDialog("Delete message?", (close) => {
      const run = async (from) => {
        await api("DELETE", `/mail/messages/${m.id}?from=${from}`);
        close();
        removeFromView(m);
        toast(from === "server" ? "Deleted here. It will be deleted on the server shortly." : "Deleted from MailDaemon. It stays on the server and will not be downloaded again.");
        await loadSidebar();
      };
      const btn = (label, cls, from) => h("button", { type: "button", class: cls, onclick: async (e) => {
        e.target.disabled = true;
        try { await run(from); } catch (err) { e.target.disabled = false; toast(err.message, "bad"); }
      } }, label);
      return h("div", null,
        h("p", null, `“${m.subject || "(no subject)"}” from ${m.from_name || m.from_address || "unknown sender"}.`),
        onServer ? h("div", { class: "choice" },
          h("div", null, btn("Delete from MailDaemon only", "", "maildaemon"),
            h("p", { class: "muted small" }, "The message stays on the mail server and will not be downloaded again.")),
          h("div", null, btn("Delete from MailDaemon and the server", "danger solid", "server"),
            h("p", { class: "muted small" }, account.in_protocol === "imap"
              ? `Permanently deletes it from the folder “${folder.role === "inbox" ? "Inbox" : folder.name}” on ${account.in_host}. This cannot be undone.`
              : `Permanently deletes it from ${account.in_host}. This cannot be undone.`)))
          : h("div", { class: "choice" },
            h("div", null, btn("Delete from MailDaemon", "danger solid", "maildaemon"),
              h("p", { class: "muted small" }, "This copy exists only in MailDaemon. This cannot be undone."))),
        h("div", { class: "form-actions" }, h("button", { type: "button", onclick: close }, "Cancel")));
    });
  }

  function moveControl(m, account, folder) {
    if (!account || account.in_protocol !== "imap" || !folder || folder.local) return null;
    const targets = st.mailboxes.filter((x) => x.account_id === m.account_id && !x.local && x.id !== m.mailbox_id);
    if (!targets.length) return null;
    const sel = h("select", { class: "small-select", "aria-label": "Move to folder" },
      h("option", { value: "" }, "Move to…"),
      targets.map((x) => h("option", { value: x.id }, x.role === "inbox" ? "Inbox" : x.name)));
    sel.addEventListener("change", async () => {
      const target = targets.find((x) => x.id === sel.value);
      if (!target) return;
      try {
        await api("POST", `/mail/messages/${m.id}/move`, { mailbox_id: target.id });
        if (st.mailbox) removeFromView(m);
        else { st.open = null; layout.classList.remove("reading"); await loadList(true); }
        toast(`Moved to “${target.role === "inbox" ? "Inbox" : target.name}”, here and on the server.`);
        await loadSidebar();
      } catch (err) {
        sel.value = "";
        toast(err.message, "bad");
      }
    });
    return sel;
  }

  // ---- compose ----

  function quote(m) {
    const who = m.from_name || m.from_address;
    return `\n\nOn ${fmtDateTime(m.header_date || m.date)}, ${who} wrote:\n` +
      (m.text_body || "").split("\n").map((l) => "> " + l).join("\n");
  }

  function replyDraft(m, all) {
    const own = new Set(st.accounts.map((a) => a.email.toLowerCase()));
    const pick = (f) => m.addresses.filter((a) => a.field === f && a.address);
    const fmt = (a) => a.name ? `"${a.name.replace(/"/g, "")}" <${a.address}>` : a.address;
    const replyTo = pick("reply-to").length ? pick("reply-to") : pick("from");
    let to = replyTo, cc = [];
    if (all) {
      to = [...replyTo, ...pick("to")].filter((a) => !own.has(a.address.toLowerCase()));
      cc = pick("cc").filter((a) => !own.has(a.address.toLowerCase()));
    }
    const subj = m.subject || "";
    return {
      account_id: m.account_id,
      to: [...new Map(to.map((a) => [a.address.toLowerCase(), fmt(a)])).values()].join(", "),
      cc: cc.map(fmt).join(", "),
      subject: /^re:/i.test(subj) ? subj : `Re: ${subj}`,
      body: quote(m),
      in_reply_to: m.message_id,
      source_id: m.id,
      references: [m.references, m.message_id].filter(Boolean).join(" "),
    };
  }

  async function forward(m) {
    const atts = (m.parts || []).filter((p) => !p.multipart && p.path !== "" &&
      (p.disposition === "attachment" || p.filename));
    const files = [];
    for (const p of atts) {
      const res = await fetch(`/api/v1/mail/parts/${p.id}/content`, { credentials: "same-origin" });
      if (!res.ok) continue;
      files.push({ filename: p.filename || `part-${p.path}`, content_type: p.content_type, data: await toBase64(await res.blob()) });
    }
    const subj = m.subject || "";
    compose({
      account_id: m.account_id,
      subject: /^fwd?:/i.test(subj) ? subj : `Fwd: ${subj}`,
      body: `\n\n---------- Forwarded message ----------\nFrom: ${addrs(m, "from") || m.from_address}\n` +
        `Date: ${fmtDateTime(m.header_date || m.date)}\nSubject: ${subj}\nTo: ${addrs(m, "to")}\n\n${m.text_body || ""}`,
      attachments: files,
    });
  }

  function toBase64(blob) {
    return new Promise((resolve, reject) => {
      const r = new FileReader();
      r.onload = () => resolve(String(r.result).split(",", 2)[1] || "");
      r.onerror = () => reject(r.error);
      r.readAsDataURL(blob);
    });
  }

  function compose(draft) {
    const attachments = [...(draft.attachments || [])];
    openDialog(draft.in_reply_to ? "Reply" : "New message", (close) => {
      const attList = h("div", { class: "att-list" });
      const drawAtts = () => attList.replaceChildren(...attachments.map((a, i) => h("span", { class: "badge" },
        `${a.filename} (${fmtSize(Math.floor(a.data.length * 3 / 4))}) `,
        h("button", { type: "button", class: "ghost small", "aria-label": `Remove ${a.filename}`,
          onclick: () => { attachments.splice(i, 1); drawAtts(); } }, "✕"))));
      const fileInput = h("input", { type: "file", multiple: true, class: "visually-hidden", id: "compose-files" });
      fileInput.addEventListener("change", async () => {
        for (const f of fileInput.files) {
          attachments.push({ filename: f.name, content_type: f.type, data: await toBase64(f) });
        }
        fileInput.value = "";
        drawAtts();
      });
      const body = h("textarea", { name: "body", rows: "12", class: "compose-body", "aria-label": "Message text" });
      body.value = draft.body || "";
      const form = h("form", null,
        formError(),
        field({ label: "From", name: "account_id", type: "select", value: draft.account_id || st.accounts[0]?.id,
          options: st.accounts.map((a) => [a.id, `${a.sender_name ? a.sender_name + " " : ""}<${a.email}> (${a.name})`]) }),
        field({ label: "To", name: "to", value: draft.to, required: false, placeholder: "name@example.com, other@example.com" }),
        h("div", { class: "grid-2" },
          field({ label: "Cc", name: "cc", value: draft.cc }),
          field({ label: "Bcc", name: "bcc", value: draft.bcc, help: "Bcc recipients are hidden from everyone else." })),
        field({ label: "Subject", name: "subject", value: draft.subject, maxlength: 900 }),
        draft.source_id && st.ai.available ? aiDraftRow(draft.source_id, body) : null,
        h("div", { class: "field" }, body, h("span", { class: "error" })),
        h("div", { class: "toolbar mb" },
          h("label", { for: "compose-files", class: "btn small" }, "Attach files"), fileInput,
          h("span", { class: "muted small" }, "Up to 25 MB in total."), attList),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, "Discard"),
          h("button", { type: "submit", class: "primary", "data-busy": "Sending…" }, "Send")));
      drawAtts();
      setTimeout(() => (draft.to ? body : form.elements.to).focus(), 0);
      return bindForm(form, async (v) => {
        const r = await api("POST", "/mail/send", {
          account_id: v.account_id, to: v.to, cc: v.cc, bcc: v.bcc, subject: v.subject, body: body.value,
          in_reply_to: draft.in_reply_to || "", references: draft.references || "", attachments,
        });
        close();
        toast(r.warning || `Message sent. A copy is in “${r.saved_in}”.`);
        await loadSidebar();
        await loadList(true);
      });
    }, "wide");
  }

  // ---- account settings ----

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
        h("p", { class: "muted small mb" }, "Downloading never changes anything on the server. Marking as read or unread, moving, and deleting with “and the server” are applied there."),
        a?.pending_changes ? h("div", { class: "banner" },
          h("p", null, `${a.pending_changes} change(s) are waiting to be applied on the server.` +
            (a.pending_changes_error ? ` Last error: ${a.pending_changes_error}` : "")),
          h("div", { class: "toolbar mt" },
            h("button", { type: "button", class: "small", onclick: async () => {
              await api("POST", `/mail/accounts/${a.id}/changes?action=retry`); toast("Retrying now."); close(); await loadSidebar(); poll(5000);
            } }, "Retry now"),
            h("button", { type: "button", class: "small danger", onclick: async () => {
              await api("POST", `/mail/accounts/${a.id}/changes?action=discard`); toast("Pending changes discarded. They stay applied in MailDaemon only."); close(); await loadSidebar();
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
        await loadSidebar();
        await loadList();
        poll(5000);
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
      auth_method: el.auth_method.value, oauth_flow_id: flowID || "", save_sent_to_server: el.save_sent_to_server.checked,
      account_id: a ? a.id : undefined,
    };
  }

  async function test(form, a) {
    const out = form.querySelector(".test-results");
    out.replaceChildren(h("p", { class: "muted small" }, "Connecting to both servers…"));
    try {
      const r = await api("POST", "/mail/accounts/test", payload(form, a));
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
        if (st.open && st.open.account_id === a.id) st.open = null;
        st.mailbox = null;
        toast(`${a.name} was removed.`);
        await loadSidebar();
        await loadList();
      },
    });
  }

  st.providers = await api("GET", "/mail/providers").catch(() => ({ microsoft: false }));
  st.ai = await api("GET", "/ai/status").catch(() => ({ available: false, reason: "AI status could not be loaded.", model: "" }));
  await loadSidebar();
  await loadList();
  poll();
}
