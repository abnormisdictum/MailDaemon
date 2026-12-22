// The message list: search, filters, sort, collapsible groups (starred
// first, then by importance), selection and actions on the selection.
import { h, api, toast } from "../lib.js";
import { icon, iconButton, menu, popover, onContext, onLongPress, contextMenu } from "../ui.js";
import { importanceIcon } from "./actions.js";
import { buildThreads, fmtShort, fmtSize, plural, sender, subjectOf, tagChip, loadPref, savePref } from "./util.js";

const PREFS = "md-list-prefs";
const GROUPS_FOLDED = "md-folded-groups";

const SORTS = [
  ["date-desc", "Newest first"], ["date-asc", "Oldest first"],
  ["from-asc", "Sender A–Z"], ["from-desc", "Sender Z–A"],
  ["subject-asc", "Subject A–Z"], ["subject-desc", "Subject Z–A"],
  ["size-desc", "Largest first"], ["size-asc", "Smallest first"],
];
const SHOWS = [["", "All messages"], ["unread", "Unread"], ["read", "Read"], ["attachments", "With attachments"]];

// The starred group is always first; the others split the rest by importance.
const GROUPS = [
  { key: "starred", title: "Starred", icon: "star", q: { starred: "1" } },
  { key: "high", title: "Important", icon: "chevron-double-up", q: { starred: "0", importance: "1" } },
  { key: "normal", title: "Everything else", icon: "email-outline", q: { starred: "0", importance: "0" } },
  { key: "low", title: "Low priority", icon: "chevron-double-down", q: { starred: "0", importance: "-1" } },
];
const ALL = [{ key: "all", title: "Messages", icon: "email-outline", q: {} }];

const PAGE = 50;

function loadPrefs() {
  const p = loadPref(PREFS, {});
  return {
    show: SHOWS.some(([v]) => v === p.show) ? p.show : "",
    sort: SORTS.some(([v]) => v === p.sort) ? p.sort : "date-desc",
    grouped: p.grouped !== false,
    threaded: p.threaded === true,
    from: "", since: "", until: "",
  };
}

export function messageList(ctx) {
  const { st } = ctx;
  st.filter = loadPrefs();
  st.q = "";
  st.sel = new Set();
  st.selAll = false;
  const folded = new Set(loadPref(GROUPS_FOLDED, []));
  let groups = []; // { def, messages, next, total }
  let lastClicked = null;
  const openThreads = new Set(); // conversations shown expanded, by their first message
  let seq = 0;

  const el = h("section", { class: "mail-list", "aria-label": "Messages" });
  const search = h("input", { type: "search", placeholder: "Search subject, sender or text", "aria-label": "Search mail" });
  let searchTimer;
  search.addEventListener("input", () => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => { st.q = search.value.trim(); clearSelection(); load().catch(report); }, 300);
  });
  const bar = h("div", { class: "list-bar", role: "toolbar", "aria-label": "Message list" });
  const title = h("h2", { class: "list-title" });
  const head = h("div", { class: "list-head" },
    iconButton("menu", "Folders", () => ctx.toggleFolders(), { cls: "ghost narrow-only" }), title,
    iconButton("creation", "Ask AI about your mail", () => ctx.ask({}), { cls: "ghost narrow-only" }));
  // On phones, writing is one thumb away.
  const fab = h("button", { type: "button", class: "fab", title: "Compose", "aria-label": "Compose", onclick: () => ctx.compose({}) },
    icon("email-edit-outline", { size: 24 }));
  const chips = h("div", { class: "filter-chips" });
  const rows = h("div", { class: "rows", role: "list", "aria-label": "Messages" });
  const report = (e) => toast(e.message, "bad");

  const savePrefs = () => savePref(PREFS, { show: st.filter.show, sort: st.filter.sort, grouped: st.filter.grouped, threaded: st.filter.threaded });

  // baseQuery is the current view, search and filters as list parameters
  // (also how a bulk action selects every matching message).
  function baseQuery() {
    const f = st.filter;
    const [sort, order] = f.sort.split("-");
    const q = { mailbox: st.view.mailbox || "", q: st.q, sort, order };
    if (st.view.tag) q.tag = st.view.tag;
    if (st.view.account) q.account = st.view.account;
    if (f.show === "unread") q.unread = "1";
    if (f.show === "read") q.unread = "0";
    if (f.show === "attachments") q.attachments = "1";
    if (f.from) q.from = f.from;
    if (f.since) q.since = f.since;
    if (f.until) q.until = f.until;
    return q;
  }
  const filtering = () => !!(st.q || st.filter.show || st.filter.from || st.filter.since || st.filter.until || st.view.tag);

  async function fetchGroup(g, after) {
    const q = { ...baseQuery(), ...g.def.q, limit: String(folded.has(g.def.key) && !after ? 1 : PAGE) };
    if (after) q.after = after;
    return api("GET", `/mail/messages?${new URLSearchParams(q)}`);
  }

  // load reloads every group. keep leaves the scroll position.
  async function load(keep = false) {
    const mine = ++seq;
    const defs = st.filter.grouped ? GROUPS : ALL;
    const results = await Promise.all(defs.map((def) => fetchGroup({ def })));
    if (mine !== seq) return; // a newer load is under way
    groups = defs.map((def, i) => ({ def, messages: folded.has(def.key) ? [] : results[i].messages,
      next: folded.has(def.key) ? "" : results[i].next, total: results[i].total ?? results[i].messages.length }));
    st.total = groups.reduce((n, g) => n + g.total, 0);
    st.messages = groups.flatMap((g) => g.messages);
    if (!st.selAll) {
      const visible = new Set(st.messages.map((m) => m.id));
      st.sel = new Set([...st.sel].filter((id) => visible.has(id)));
    }
    if (!keep) rows.scrollTop = 0;
    draw();
  }

  async function loadMore(g, btn) {
    btn.disabled = true;
    try {
      const r = await fetchGroup(g, g.next);
      g.messages = g.messages.concat(r.messages);
      g.next = r.next;
      st.messages = groups.flatMap((x) => x.messages);
      if (st.selAll) r.messages.forEach((m) => st.sel.add(m.id));
      draw();
    } catch (e) { btn.disabled = false; report(e); }
  }

  function toggleGroup(g) {
    if (folded.has(g.def.key)) folded.delete(g.def.key); else folded.add(g.def.key);
    savePref(GROUPS_FOLDED, [...folded]);
    load(true).catch(report);
  }

  function setFilter(changes) {
    Object.assign(st.filter, changes);
    savePrefs();
    clearSelection();
    load().catch(report);
  }

  // ---- selection ----

  function clearSelection() {
    st.sel.clear();
    st.selAll = false;
    lastClicked = null;
  }
  const selectedCount = () => (st.selAll ? st.total : st.sel.size);

  // selection is the selected messages as an action target.
  function selection() {
    if (st.selAll) return { filter: baseQuery(), count: st.total };
    const ids = [...st.sel];
    return { ids, count: ids.length, msgs: st.messages.filter((m) => st.sel.has(m.id)) };
  }

  function select(m, on, range) {
    st.selAll = false;
    if (range && lastClicked) {
      const list = st.messages;
      const a = list.findIndex((x) => x.id === lastClicked), b = list.findIndex((x) => x.id === m.id);
      if (a >= 0 && b >= 0) list.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((x) => (on ? st.sel.add(x.id) : st.sel.delete(x.id)));
    } else if (on) st.sel.add(m.id);
    else st.sel.delete(m.id);
    lastClicked = m.id;
    draw();
  }

  // selectMany selects or unselects a whole conversation.
  function selectMany(ids, on) {
    st.selAll = false;
    ids.forEach((id) => (on ? st.sel.add(id) : st.sel.delete(id)));
    lastClicked = ids[0];
    draw();
  }

  function setThreaded(on) {
    st.filter.threaded = on;
    savePrefs();
    draw();
  }

  const onKey = (e) => {
    if (!el.isConnected) { document.removeEventListener("keydown", onKey); return; }
    if (e.key === "Escape" && selectedCount() && !document.querySelector("dialog[open], .popover")) { clearSelection(); draw(); }
  };
  document.addEventListener("keydown", onKey);

  // ---- toolbar ----

  function filterPopover(anchor) {
    popover(anchor, (close) => {
      const show = h("select", { "aria-label": "Show" }, SHOWS.map(([v, l]) => h("option", { value: v }, l)));
      show.value = st.filter.show;
      const from = h("input", { type: "search", value: st.filter.from, placeholder: "Name or address" });
      const since = h("input", { type: "date", value: st.filter.since });
      const until = h("input", { type: "date", value: st.filter.until });
      const form = h("form", { class: "pop-body filter-form" },
        h("h3", { class: "pop-title" }, "Filter messages"),
        h("label", { class: "inline-field" }, "Show", show),
        h("label", { class: "inline-field" }, "From", from),
        h("div", { class: "grid-2" }, h("label", { class: "inline-field" }, "Since", since), h("label", { class: "inline-field" }, "Until", until)),
        h("div", { class: "pop-actions" },
          h("button", { type: "button", class: "ghost", onclick: () => { close(); setFilter({ show: "", from: "", since: "", until: "" }); } }, "Clear"),
          h("button", { type: "submit", class: "primary" }, "Apply")));
      form.addEventListener("submit", (e) => {
        e.preventDefault();
        close();
        setFilter({ show: show.value, from: from.value.trim(), since: since.value, until: until.value });
      });
      return form;
    }, { label: "Filter messages" });
  }

  function sortMenu(anchor) {
    menu(anchor, [
      ...SORTS.map(([v, l]) => ({ label: l, checked: st.filter.sort === v, action: () => setFilter({ sort: v }) })),
      "-",
      { label: "Group by starred and importance", checked: st.filter.grouped, action: () => setFilter({ grouped: !st.filter.grouped }) },
      { label: "Group messages of the same conversation", checked: st.filter.threaded, action: () => setThreaded(!st.filter.threaded) },
    ]);
  }

  function drawChips() {
    const chip = (label, clear) => h("span", { class: "filter-chip" }, label,
      iconButton("close", `Remove the filter: ${label}`, clear, { size: 14, cls: "ghost tiny" }));
    const f = st.filter;
    const list = [
      st.view.tag ? chip(`Tag: ${st.view.tag}`, () => ctx.showView({ ...st.view, tag: "" })) : null,
      st.view.account ? chip(`Account: ${ctx.account(st.view.account)?.name || "?"}`, () => ctx.showView({ ...st.view, account: "" })) : null,
      f.show ? chip(SHOWS.find(([v]) => v === f.show)[1], () => setFilter({ show: "" })) : null,
      f.from ? chip(`From: ${f.from}`, () => setFilter({ from: "" })) : null,
      f.since ? chip(`Since ${f.since}`, () => setFilter({ since: "" })) : null,
      f.until ? chip(`Until ${f.until}`, () => setFilter({ until: "" })) : null,
    ].filter(Boolean);
    chips.hidden = !list.length;
    chips.replaceChildren(...list);
  }

  function drawBar() {
    const n = selectedCount();
    const allLoaded = st.messages.length > 0 && st.messages.every((m) => st.sel.has(m.id));
    const box = h("input", { type: "checkbox", class: "select-all", checked: n > 0,
      "aria-label": n ? "Clear the selection" : "Select all loaded messages", title: n ? "Clear the selection" : "Select all loaded messages" });
    box.indeterminate = n > 0 && !allLoaded && !st.selAll;
    box.addEventListener("change", () => {
      if (n) clearSelection(); else st.messages.forEach((m) => st.sel.add(m.id));
      draw();
    });
    if (!n) {
      const extra = !!(st.filter.show || st.filter.from || st.filter.since || st.filter.until);
      bar.replaceChildren(box,
        iconButton("filter-variant", extra ? "Filters (active)" : "Filter", (e) => filterPopover(e.currentTarget), { cls: "ghost" + (extra ? " on" : "") }),
        iconButton("sort-variant", `Sort: ${SORTS.find(([v]) => v === st.filter.sort)[1]}`, (e) => sortMenu(e.currentTarget), { cls: "ghost" }),
        iconButton(st.filter.grouped ? "format-list-group" : "email-outline",
          st.filter.grouped ? "Grouped by starred and importance: click to show one list" : "One list: click to group by starred and importance",
          () => setFilter({ grouped: !st.filter.grouped }), { cls: "ghost" + (st.filter.grouped ? " on" : ""), pressed: st.filter.grouped }),
        iconButton("forum-outline",
          st.filter.threaded ? "Conversations: click to show every message separately" : "Click to group messages of the same conversation",
          () => setThreaded(!st.filter.threaded), { cls: "ghost" + (st.filter.threaded ? " on" : ""), pressed: st.filter.threaded }),
        iconButton("sync", "Refresh", () => ctx.reload().catch(report), { cls: "ghost" }),
        h("span", { class: "list-count muted small" }, plural(st.total || 0, "message")));
      return;
    }
    const target = selection();
    const a = ctx.actions;
    bar.replaceChildren(...[box,
      h("span", { class: "sel-count" }, `${n.toLocaleString()} selected`),
      iconButton("email-open-outline", "Mark as read", () => a.act(target, { type: "seen" }).catch(report), { cls: "ghost" }),
      iconButton("email-mark-as-unread", "Mark as unread", () => a.act(target, { type: "unseen" }).catch(report), { cls: "ghost" }),
      iconButton("star-outline", "Star", () => a.act(target, { type: "star" }).catch(report), { cls: "ghost" }),
      iconButton("chevron-double-up", "Importance", (e) => menu(e.currentTarget, a.importanceItems(target)), { cls: "ghost" }),
      iconButton("tag-outline", "Tags", (e) => a.tagEditor(e.currentTarget, target), { cls: "ghost" }),
      a.canMove(target) ? iconButton("folder-move-outline", "Move to folder", (e) => menu(e.currentTarget, a.moveItems(target)), { cls: "ghost" }) : null,
      iconButton(a.spamAction(target).icon, a.spamAction(target).label, () => a.markSpam(target), { cls: "ghost" }),
      iconButton("delete-outline", "Delete", (e) => a.confirmDelete(e.currentTarget, target), { cls: "ghost danger" }),
      iconButton("dots-vertical", "More actions", (e) => menu(e.currentTarget, [
        allLoaded && !st.selAll && st.total > st.messages.length
          ? { label: `Select all ${st.total.toLocaleString()} matching`, icon: "check-all", action: () => { st.selAll = true; draw(); } } : null,
        { label: "Remove star", icon: "star-off-outline", action: () => a.act(target, { type: "unstar" }) },
        { label: "Clear selection", icon: "close", action: () => { clearSelection(); draw(); } },
      ].filter(Boolean), { align: "end" }), { cls: "ghost" }),
      allLoaded && !st.selAll && st.total > st.messages.length
        ? h("button", { type: "button", class: "small link-btn", onclick: () => { st.selAll = true; draw(); } }, `Select all ${st.total.toLocaleString()}`)
        : null].filter(Boolean));
  }

  // ---- rows ----

  // row draws a message. For the first message of a conversation, thread is
  // the conversation (it then stands for all its messages); child marks the
  // other messages of an expanded conversation.
  function row(m, thread, child) {
    const ids = thread ? thread.messages.map((x) => x.id) : [m.id];
    const n = ids.length;
    const checked = st.selAll || ids.every((id) => st.sel.has(id));
    const selecting = selectedCount() > 0;
    const pick = (on, range) => (thread ? selectMany(ids, on) : select(m, on, range));
    const box = h("input", { type: "checkbox", checked, "aria-label": thread ? `Select the conversation “${subjectOf(m)}”` : `Select “${subjectOf(m)}”` });
    box.addEventListener("click", (e) => pick(e.target.checked, e.shiftKey));
    const star = h("button", { type: "button", class: "row-star" + (m.starred ? " on" : ""),
      title: m.starred ? "Remove the star" : "Star", "aria-label": m.starred ? "Remove the star" : "Star", "aria-pressed": String(m.starred),
      onclick: () => ctx.actions.toggleStar(m) }, icon(m.starred ? "star" : "star-outline", { size: 18 }));
    const target = { ids, count: n, msgs: thread ? thread.messages : [m] };
    const spam = ctx.actions.spamAction(target);
    const spamButton = h("button", { type: "button", class: "row-spam" + (spam.type === "spam" ? "" : " undo"), title: spam.label,
      "aria-label": spam.label, onclick: () => ctx.actions.markSpam(target) }, icon(spam.icon, { size: 18 }));
    const tags = m.tags || [];
    const el = h("div", { role: "listitem", "data-id": m.id,
      class: "row" + ((thread ? thread.messages.some((x) => !x.seen) : !m.seen) ? " unseen" : "") + (child ? " child" : "")
        + (st.open && ids.includes(st.open.id) ? " active" : "") + (checked ? " checked" : "") },
    h("div", { class: "row-side" }, h("label", { class: "row-check", title: "Select (Shift-click selects a range)" }, box), star),
    h("button", { type: "button", class: "row-open", onclick: (e) => {
      if (selecting && !e.ctrlKey && !e.metaKey) { pick(!checked, e.shiftKey); return; }
      if (e.ctrlKey || e.metaKey) { pick(!checked, false); return; }
      ctx.openMessage(m.id);
    } },
    h("div", { class: "row-top" },
      h("span", { class: "row-from" }, sender(m)),
      thread ? threadCount(thread) : null,
      h("span", { class: "row-date" }, st.filter.sort.startsWith("size") ? fmtSize(m.size) : fmtShort(m.date))),
    h("div", { class: "row-subject" }, importanceIcon(m.importance),
      m.spam ? h("span", { class: "badge bad" }, "Spam") : null, h("span", { class: "row-subject-text" }, subjectOf(m)),
      m.has_attachments ? icon("attachment", { size: 16, cls: "muted", label: "Has attachments" }) : null),
    h("div", { class: "row-snippet" }, m.snippet),
    tags.length ? h("div", { class: "row-tags" }, tags.map((t) => tagChip(t))) : null), spamButton);
    el.addEventListener("contextmenu", (e) => {
      // A right-click on a selected message acts on the whole selection.
      if (checked && selectedCount() > 1) contextMenu(e, ctx.actions.targetItems(selection(), el));
      else if (thread) contextMenu(e, ctx.actions.targetItems(target, el));
      else contextMenu(e, ctx.actions.messageItems(m, el));
    });
    // On a touch screen a long press selects, as in phone mail apps; the
    // selection bar then has every action.
    onLongPress(el, () => pick(!checked, false));
    return el;
  }

  // threadCount is the badge of a conversation: how many messages it has,
  // and a click shows or hides the others.
  function threadCount(thread) {
    const n = thread.messages.length;
    const open = openThreads.has(thread.head.id);
    const toggle = () => { if (open) openThreads.delete(thread.head.id); else openThreads.add(thread.head.id); draw(); };
    const badge = h("span", { role: "button", tabindex: "0", class: "thread-count", "aria-expanded": String(open),
      title: open ? "Hide the other messages of this conversation" : `Show the ${n} messages of this conversation`,
      onclick: (e) => { e.stopPropagation(); toggle(); },
      onkeydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); e.stopPropagation(); toggle(); } } },
    String(n), icon("chevron-down", { size: 14 }));
    return badge;
  }

  // threadRows draws a group as conversations: one row for each, and below it
  // the other messages when it is expanded.
  function threadRows(list) {
    const out = [];
    for (const t of buildThreads(list)) {
      const many = t.messages.length > 1;
      out.push(row(t.head, many ? t : null));
      if (many && openThreads.has(t.head.id)) t.messages.slice(1).forEach((x) => out.push(row(x, null, true)));
    }
    return out;
  }

  function groupBlock(g, showHead) {
    const isFolded = folded.has(g.def.key);
    const head = showHead ? h("button", { type: "button", class: "group-head", "aria-expanded": String(!isFolded),
      onclick: () => toggleGroup(g) },
    icon(isFolded ? "chevron-right" : "chevron-down", { size: 18 }),
    icon(g.def.icon, { size: 18, cls: "group-icon " + g.def.key }),
    h("span", { class: "group-title" }, g.def.title),
    h("span", { class: "group-count" }, g.total.toLocaleString())) : null;
    if (head) {
      onContext(head, () => [
        { label: isFolded ? "Expand" : "Collapse", icon: isFolded ? "unfold-more-horizontal" : "unfold-less-horizontal", action: () => toggleGroup(g) },
        { label: "Collapse all groups", icon: "unfold-less-horizontal", action: () => { GROUPS.forEach((x) => folded.add(x.key)); savePref(GROUPS_FOLDED, [...folded]); load(true).catch(report); } },
        { label: "Expand all groups", icon: "unfold-more-horizontal", action: () => { folded.clear(); savePref(GROUPS_FOLDED, []); load(true).catch(report); } },
        "-",
        { label: "Show one list", icon: "email-outline", action: () => setFilter({ grouped: false }) },
      ]);
    }
    const more = g.next && !isFolded ? h("div", { class: "more" }, h("button", { type: "button", class: "block small",
      onclick: (e) => loadMore(g, e.currentTarget) }, `Load more (${(g.total - g.messages.length).toLocaleString()} more)`)) : null;
    return h("div", { class: "group" + (isFolded ? " folded" : ""), role: "group", "aria-label": g.def.title },
      head, isFolded ? null : (st.filter.threaded ? threadRows(g.messages) : g.messages.map((x) => row(x))), more);
  }

  function draw() {
    if (!st.accounts.length) {
      el.replaceChildren(h("div", { class: "empty" },
        h("h2", null, "Add your first mail account"),
        h("p", null, "MailDaemon keeps a complete copy of every folder of your existing accounts (IMAP) or of the inbox (POP3), and sends through their SMTP server. Nothing is deleted on the server unless you ask."),
        h("button", { class: "primary", onclick: () => ctx.editAccount(null) }, icon("email-plus-outline"), "Add account")));
      return;
    }
    if (!el.contains(search)) {
      el.replaceChildren(h("div", { class: "list-tools" }, head,
        h("div", { class: "search-box" }, icon("magnify", { size: 18 }), search), bar, chips), rows, fab);
    }
    title.textContent = ctx.viewTitle();
    drawBar();
    drawChips();
    rows.classList.toggle("selecting", selectedCount() > 0);
    const shown = groups.filter((g) => g.total > 0);
    // One plain group needs no heading.
    const heads = st.filter.grouped && !(shown.length === 1 && shown[0].def.key === "normal");
    rows.replaceChildren(...(shown.length ? shown.map((g) => groupBlock(g, heads))
      : [h("p", { class: "muted empty-list" }, filtering() ? "No messages match the search or filters." : "No messages here yet.")]));
  }

  function resetSearch() {
    st.q = "";
    search.value = "";
  }

  return { el, load, draw, clearSelection, resetSearch, selection, baseQuery };
}
