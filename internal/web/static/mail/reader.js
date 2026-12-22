// The reading pane: one message with its actions, body and attachments.
// HTML mail is shown sanitized in a sandboxed frame without scripts, with
// remote content blocked until the user allows it (see bodyView).
import { h, apiStream, streamText, openDialog, fmtDateTime, toast } from "../lib.js";
import { renderMarkdown, looksLikeMarkdown } from "../markdown.js";
import { icon, iconButton, menu, onContext, narrow } from "../ui.js";
import { importanceIcon } from "./actions.js";
import { addrs, fmtSize, folderPath, subjectOf, tagChip, aiNote, IMPORTANCE } from "./util.js";

export function reader(ctx) {
  const { st } = ctx;
  const el = h("section", { class: "mail-reader", "aria-label": "Message" });
  const allowRemote = new Set(); // messages whose remote content the user allowed, until the page reloads

  function empty() {
    el.replaceChildren(h("div", { class: "reader-empty" }, icon("email-open-outline", { size: 48 }),
      h("p", { class: "muted" }, "Select a message to read it.")));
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
      const prev = iconButton("chevron-left", "Previous attachment", () => go(-1), { cls: "small" });
      const next = iconButton("chevron-right", "Next attachment", () => go(1), { cls: "small" });
      const download = h("a", { class: "btn small", download: "" }, icon("download", { size: 18 }), "Download");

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
          const img = h("img", { src: url, alt: p.filename || "Attached image", class: "fit", title: "Click to switch between fit to window and actual size" });
          img.addEventListener("click", () => stage.classList.toggle("actual", img.classList.toggle("fit") === false));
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
      return h("div", { class: "viewer" }, stage,
        h("div", { class: "viewer-tools" }, prev, next, h("span", { class: "grow" }), download,
          h("button", { type: "button", class: "small", onclick: close }, "Close")));
    }, "viewer");
  }

  // ---- message body: HTML, Markdown or plain text ----

  // bodyView shows the message in the best available form, with a switch to
  // the others. Remote images and style sheets load only after the user
  // allows them, and then through MailDaemon's proxy.
  function bodyView(m) {
    const view = m.view || { format: "text" };
    const text = m.text_body || "";
    const markdown = view.format === "markdown" || (view.format === "text" && looksLikeMarkdown(text));
    const modes = [];
    if (view.format === "html") modes.push(["html", "HTML", "eye-outline"]);
    if (markdown) modes.push(["markdown", "Formatted", "text-box-outline"]);
    modes.push(["text", "Plain text", "form-textbox"]);
    let mode = modes[0][0];
    const box = h("div", { class: "mail-view" });

    function banner() {
      const trackers = view.trackers ? ` ${view.trackers} tracking pixel${view.trackers > 1 ? "s were" : " was"} removed.` : "";
      if (!view.remote) return trackers ? h("p", { class: "privacy-note" }, icon("shield-lock-outline", { size: 16 }), `Scripts are blocked.${trackers}`) : null;
      if (allowRemote.has(m.id)) {
        return h("p", { class: "privacy-note" }, icon("shield-lock-outline", { size: 16 }),
          `Remote images and styles are shown through MailDaemon, so the sender cannot see your IP address, browser or device. Scripts are blocked.${trackers}`);
      }
      return h("div", { class: "banner remote-banner", role: "region", "aria-label": "Remote content" },
        icon("image-outline", { size: 24 }),
        h("div", { class: "grow" },
          h("strong", null, `Remote images and styles are blocked (${view.remote}).`),
          h("p", null, `Loading them can tell the sender that you opened this message. If you allow them, they are fetched through MailDaemon, which hides your IP address, browser and device. Scripts stay blocked.${trackers}`)),
        h("button", { type: "button", class: "small primary", onclick: () => { allowRemote.add(m.id); draw(); } },
          "Show remote content"));
    }

    function htmlFrame() {
      const src = `/api/v1/mail/messages/${m.id}/html` + (allowRemote.has(m.id) ? "?external=1" : "");
      const frame = h("iframe", { class: "mail-html", src, title: "Message content", referrerpolicy: "no-referrer",
        sandbox: "allow-same-origin allow-popups allow-popups-to-escape-sandbox" });
      // The frame is made exactly as tall as the message (the message cannot
      // scroll on its own), so the reading pane has the only scrollbar.
      frame.addEventListener("load", () => {
        let doc, win;
        try { doc = frame.contentDocument; win = frame.contentWindow; } catch { return; }
        if (!doc || !doc.documentElement || !doc.body) return;
        let rounds = 0;
        // Mail laid out for a fixed width (often 600px) is scaled down to
        // fit a narrow pane, as phone mail apps do, instead of scrolling
        // sideways.
        const root0 = doc.documentElement;
        const avail = frame.clientWidth;
        const wide = Math.max(root0.scrollWidth, doc.body.scrollWidth);
        if (wide > avail + 4 && avail > 0) root0.style.zoom = String(Math.max(0.35, avail / wide));
        const fit = () => {
          const root = doc.documentElement;
          const content = Math.max(root.scrollHeight, doc.body.scrollHeight);
          const scrollbar = Math.max(0, win.innerHeight - root.clientHeight); // a horizontal scrollbar, if any
          const border = frame.offsetHeight - frame.clientHeight;
          const want = Math.max(80, Math.ceil(content + scrollbar + border));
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
        modes.map(([k, label, ic]) => h("button", { type: "button", class: "small" + (k === mode ? " active" : ""),
          "aria-pressed": String(k === mode), onclick: () => { mode = k; draw(); } }, icon(ic, { size: 16 }), label))) : null;
      let content;
      if (mode === "html") content = [banner(), htmlFrame()];
      else if (mode === "markdown") content = renderMarkdown(text);
      else content = h("pre", { class: "mail-body" }, text || "(This message has no text.)");
      box.replaceChildren(...[tabs, content].flat().filter(Boolean));
    }
    draw();
    return box;
  }

  // ---- AI summary ----

  async function summarize(m, btn) {
    const box = el.querySelector(".ai-summary");
    btn.disabled = true;
    box.hidden = false;
    const status = h("p", { class: "muted small" }, "Summarizing…");
    const text = h("p", { class: "ai-text" });
    const head = h("h3", { class: "subhead" }, icon("creation", { size: 18 }), "Summary");
    box.replaceChildren(head, text, status);
    try {
      const r = await apiStream("/ai/summarize", { message_id: m.id }, streamText((t, thinking) => {
        text.textContent = t;
        status.textContent = thinking ? "The model is thinking…" : "Writing…";
      }));
      box.replaceChildren(head, h("p", { class: "ai-text" }, r.summary), aiNote(r.model));
    } catch (err) {
      box.replaceChildren(h("p", { class: "result bad" }, err.message));
    } finally {
      btn.disabled = false;
    }
  }

  // ---- drawing ----

  function attachmentList(m) {
    // Images the HTML shows inline (cid:) are part of the message, not attachments.
    const inlineImage = (p) => m.view?.format === "html" && p.content_id && p.disposition !== "attachment";
    const attachments = (m.parts || []).filter((p) => !p.multipart && p.path !== "" && !inlineImage(p) &&
      (p.disposition === "attachment" || p.filename || !p.content_type.startsWith("text/")));
    if (!attachments.length) return null;
    return h("div", { class: "attachments" },
      h("h3", { class: "subhead" }, icon("attachment", { size: 18 }), `Attachments (${attachments.length})`),
      attachments.map((p) => {
        const kind = m.viewable?.[p.id];
        const name = p.filename || `Part ${p.path}`;
        const open = () => openViewer(attachments.filter((x) => m.viewable?.[x.id]), p, m.viewable);
        const download = () => { location.href = `/api/v1/mail/parts/${p.id}/content`; };
        const item = h("div", { class: "attachment" },
          kind === "image"
            ? h("button", { type: "button", class: "thumb", onclick: open, "aria-label": `View ${name}` },
              h("img", { src: `/api/v1/mail/parts/${p.id}/view`, alt: "", loading: "lazy" }))
            : h("span", { class: "thumb file", "aria-hidden": "true" },
              icon(kind === "pdf" ? "file-pdf-box" : kind === "text" ? "file-document-outline" : "file-outline", { size: 28 })),
          h("div", { class: "attachment-name" },
            kind ? h("button", { type: "button", class: "link cell-main", onclick: open }, name) : h("div", { class: "cell-main" }, name),
            h("div", { class: "cell-sub" }, `${p.content_type} · ${fmtSize(p.content_size)}`)),
          h("div", { class: "toolbar" },
            kind ? iconButton("eye-outline", `Open ${name}`, open, { cls: "ghost" }) : null,
            h("a", { class: "btn ghost icon-btn", href: `/api/v1/mail/parts/${p.id}/content`, download: "", title: `Download ${name}`, "aria-label": `Download ${name}` },
              icon("download"))));
        onContext(item, () => [
          kind ? { label: "Open", icon: "eye-outline", action: open } : null,
          { label: "Download", icon: "download", action: download },
        ].filter(Boolean));
        return item;
      }));
  }

  // spamBanner says why a message counts as spam, and takes it back.
  function spamBanner(m, target) {
    if (!m.spam) return null;
    const why = m.spam_by === "user" ? "You marked it as spam."
      : m.spam_reasons?.length ? `Because ${m.spam_reasons.join("; ")}.` : "A spam rule matched it.";
    const score = m.spam_by === "filter" ? ` Spam score: ${m.spam_score} of 100.` : "";
    return h("div", { class: "banner bad", role: "region", "aria-label": "Spam" }, icon("alert-octagon-outline", { size: 24 }),
      h("div", { class: "grow" }, h("strong", null, "This message is marked as spam."), h("p", null, why + score)),
      h("button", { type: "button", class: "small", onclick: () => ctx.actions.markSpam(target) }, "Not spam"));
  }

  function draw(m) {
    const a = ctx.actions;
    const account = ctx.account(m.account_id);
    const folder = ctx.mailbox(m.mailbox_id);
    const target = a.one(m);
    const spam = a.spamAction(target);
    const line = (label, value) => (value ? h("div", { class: "hdr-line" }, h("span", { class: "muted" }, label), h("span", null, value)) : null);
    const rootHeaders = (m.headers || []).filter((x) => x.part_path === "");
    const report = (e) => toast(e.message, "bad");
    const imp = IMPORTANCE.find(([v]) => v === m.importance);
    const summarizeBtn = st.ai.available ? iconButton("creation", "Summarize with AI", (e) => summarize(m, e.currentTarget), { cls: "ghost wide-only" }) : null;

    const tools = h("div", { class: "reader-tools", role: "toolbar", "aria-label": "Message actions" },
      iconButton("arrow-left", "Back to the list", () => ctx.closeReader(), { cls: "ghost back" }),
      iconButton("reply", "Reply", () => ctx.reply(m, false), { cls: "ghost" }),
      iconButton("reply-all", "Reply all", () => ctx.reply(m, true), { cls: "ghost wide-only" }),
      iconButton("share-outline", "Forward", () => ctx.forward(m), { cls: "ghost wide-only" }),
      h("span", { class: "tool-sep", "aria-hidden": "true" }),
      iconButton(m.starred ? "star" : "star-outline", m.starred ? "Remove the star" : "Star", () => a.toggleStar(m),
        { cls: "ghost" + (m.starred ? " starred" : ""), pressed: m.starred }),
      iconButton(imp[2], `Importance: ${imp[1].toLowerCase()}`, (e) => menu(e.currentTarget, a.importanceItems(target)), { cls: "ghost wide-only" }),
      iconButton("tag-outline", "Tags", (e) => a.tagEditor(e.currentTarget, target), { cls: "ghost" }),
      iconButton("email-mark-as-unread", "Mark as unread", () => a.act(target, { type: "unseen" }).then(() => toast(
        account?.in_protocol === "imap" && !folder?.local ? "Marked as unread, here and on the server." : "Marked as unread.")).catch(report), { cls: "ghost wide-only" }),
      a.canMove(target) ? iconButton("folder-move-outline", "Move to folder", (e) => menu(e.currentTarget, a.moveItems(target)), { cls: "ghost wide-only" }) : null,
      iconButton(spam.icon, spam.label, () => a.markSpam(target), { cls: "ghost" }),
      iconButton("delete-outline", "Delete", (e) => a.confirmDelete(e.currentTarget, target), { cls: "ghost danger" }),
      h("span", { class: "tool-sep", "aria-hidden": "true" }),
      summarizeBtn,
      iconButton("dots-vertical", "More actions", (e) => menu(e.currentTarget, [
        // On phones the toolbar shows only the main actions; the rest are here.
        ...(narrow() ? [
          { label: "Reply all", icon: "reply-all", action: () => ctx.reply(m, true) },
          { label: "Forward", icon: "share-outline", action: () => ctx.forward(m) },
          { label: "Mark as unread", icon: "email-mark-as-unread", action: () => a.act(target, { type: "unseen" }) },
          { label: "Importance", icon: imp[2], items: () => a.importanceItems(target) },
          a.canMove(target) ? { label: "Move to", icon: "folder-move-outline", items: () => a.moveItems(target) } : null,
          summarizeBtn ? { label: "Summarize with AI", icon: "creation", action: () => summarize(m, summarizeBtn) } : null,
          "-",
        ] : []),
        st.ai.available ? { label: "Ask AI about this message", icon: "creation", action: () => ctx.ask({ messageId: m.id, subject: m.subject }) } : null,
        { label: `Make a rule for mail from ${m.from_address || "this sender"}`, icon: "lightning-bolt-outline", disabled: !m.from_address,
          action: () => ctx.rules({ seed: { name: `Mail from ${m.from_name || m.from_address}`, account_id: m.account_id,
            conditions: [{ field: "from", op: "contains", value: m.from_address }] } }) },
        ...a.senderItems(m),
        { label: "Download original (.eml)", icon: "download", action: () => { location.href = `/api/v1/mail/messages/${m.id}/raw`; } },
      ].filter(Boolean), { align: "end" }), { cls: "ghost" }));

    const tags = m.tags || [];
    const article = h("article", { class: "message" },
      h("h2", { class: "msg-subject" }, importanceIcon(m.importance, 22), subjectOf(m)),
      tags.length ? h("div", { class: "msg-tags" }, tags.map((t) => tagChip(t, () => ctx.showView({ mailbox: "", tag: t })))) : null,
      h("div", { class: "hdrs" },
        line("From", addrs(m, "from") || m.from_address),
        line("Reply-To", addrs(m, "reply-to")),
        line("To", addrs(m, "to")),
        line("Cc", addrs(m, "cc")),
        line("Date", fmtDateTime(m.header_date || m.date)),
        line("Folder", [account?.name, folder && folderPath(folder)].filter(Boolean).join(" / "))),
      m.parse_errors?.length ? h("details", { class: "banner" },
        h("summary", null, `This message is malformed in ${m.parse_errors.length} place(s). Nothing was lost: the original is stored and can be downloaded.`),
        h("ul", null, m.parse_errors.map((e) => h("li", null, e)))) : null,
      spamBanner(m, target),
      h("div", { class: "ai-summary", hidden: true }),
      bodyView(m),
      attachmentList(m),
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
          p.errors?.length ? h("div", { class: "bad-text small" }, p.errors.join("; ")) : null)))))));
    // Right-clicking the message (outside its HTML frame) offers its actions.
    onContext(article, () => a.messageItems(m, article), { touch: false });
    el.replaceChildren(tools, article);
    el.scrollTop = 0;
  }

  empty();
  return { el, draw, empty };
}
