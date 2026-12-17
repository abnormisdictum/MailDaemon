// Ask AI: questions about mail, limited to an account or folder if the user
// wants, and actions the assistant proposes (changing mail now, or a rule
// for the future). A proposal is shown with what it would do and examples,
// and runs only when the user confirms it.
import { h, api, apiStream, streamText, ApiError, field, bindForm, formError, openDialog, fmtDateTime, toast } from "../lib.js";
import { icon, iconButton } from "../ui.js";
import { aiNote, folderTree, plural, folderLabel } from "./util.js";

// visibleAnswer hides the JSON block a proposal is written in while the
// answer streams; the server removes it from the final answer.
const visibleAnswer = (t) => t.replace(/```(?:json)?\s*\{[\s\S]*?(?:```|$)/g, "").trim();

export function assistant(ctx) {
  const { st } = ctx;
  st.aiHistory = st.aiHistory || [];
  let models = null;

  async function modelOptions() {
    if (!models) {
      try { models = (await api("GET", "/ai/models")).models; } catch { models = []; }
    }
    const list = models.includes(st.ai.model) || !st.ai.model ? models : [st.ai.model, ...models];
    return list.map((m) => [m, m === st.ai.model ? `${m} (default)` : m]);
  }

  // scopeOptions lists "all mail", each account and each folder the user
  // allows the AI to read.
  async function scopeOptions() {
    let scope = { accounts: [], mailboxes: [] };
    try { scope = (await api("GET", "/me/prefs")).ai_scope || scope; } catch { /* the server checks anyway */ }
    const limited = (scope.accounts || []).length + (scope.mailboxes || []).length > 0;
    const accOK = (id) => !limited || scope.accounts.includes(id);
    const boxOK = (b) => !limited || scope.accounts.includes(b.account_id) || scope.mailboxes.includes(b.id);
    const opts = [["", limited ? "All mail the AI may read" : "All my mail"]];
    for (const a of st.accounts) {
      const boxes = folderTree(st.mailboxes.filter((b) => b.account_id === a.id)).filter(({ box }) => boxOK(box));
      if (!accOK(a.id) && !boxes.length) continue;
      if (accOK(a.id)) opts.push([`a:${a.id}`, `${a.name}: every folder`]);
      for (const { box, depth } of boxes) opts.push([`m:${box.id}`, `${a.name}: ${" ".repeat(depth)}${folderLabel(box)}`]);
    }
    return { opts, limited };
  }

  function proposalCard(entry) {
    const p = entry.proposal;
    const card = h("div", { class: "proposal", role: "region", "aria-label": "Proposed action" });
    const draw = () => {
      const kindLabel = p.kind === "rule" ? (p.apply_to_existing ? "New rule, also applied to existing mail" : "New rule for future mail") : "Change existing mail";
      const head = h("div", { class: "proposal-head" }, icon(p.kind === "rule" ? "lightning-bolt-outline" : "check-all", { size: 20 }),
        h("div", null, h("strong", null, p.name || "Proposed action"), h("div", { class: "muted small" }, kindLabel)));
      if (p.error) {
        card.replaceChildren(head, h("p", { class: "result bad" }, `The assistant proposed something that cannot be done: ${p.error}`));
        return;
      }
      const parts = [head, h("p", { class: "proposal-desc" }, p.description)];
      if (p.kind === "once" || p.apply_to_existing) {
        parts.push(h("p", { class: "small" }, p.matched
          ? `Matches ${plural(p.matched, "message")} among your newest ${p.scanned.toLocaleString()}.`
          : `No message among your newest ${p.scanned.toLocaleString()} matches right now.`));
      }
      if (p.examples?.length) {
        parts.push(h("div", { class: "small muted" }, "For example:"), h("ul", { class: "examples" }, p.examples.map((x) =>
          h("li", null, h("button", { type: "button", class: "link", onclick: () => { entry.close?.(); ctx.openMessage(x.id); } },
            x.subject || "(no subject)"), h("span", { class: "muted" }, ` · ${x.from} · ${x.date}`)))));
      }
      if (p.kind === "rule") parts.push(h("p", { class: "muted small" }, "The rule runs on new mail that arrives in your inbox. You can change or remove it under Rules."));
      if (entry.outcome) {
        parts.push(h("p", { class: "result ok" }, entry.outcome));
      } else if (entry.discarded) {
        parts.push(h("p", { class: "muted small" }, "Cancelled. Nothing was changed."));
      } else {
        const err = h("p", { class: "result bad", role: "alert", hidden: true });
        const yes = h("button", { type: "button", class: "primary" }, icon("check", { size: 18 }),
          p.kind === "rule" ? "Create the rule" : `Apply to ${plural(p.matched, "message")}`);
        yes.disabled = p.kind === "once" && !p.matched;
        const no = h("button", { type: "button" }, "Cancel");
        yes.addEventListener("click", async () => {
          yes.disabled = no.disabled = true;
          try {
            const r = await api("POST", `/ai/proposals/${p.id}`);
            const o = r.outcome;
            entry.outcome = [r.rule ? `Rule “${r.rule.name}” created.` : "",
              o ? `${plural(o.changed, "message")} changed.` + (o.errors?.length ? ` ${o.errors.length} problem(s): ${o.errors[0]}` : "") : ""].filter(Boolean).join(" ");
            draw();
            await ctx.reload();
          } catch (e) {
            err.hidden = false;
            err.textContent = e.message;
            if (e instanceof ApiError && e.status === 410) { entry.discarded = true; }
            no.disabled = false;
            yes.disabled = e instanceof ApiError && e.status === 410;
          }
        });
        no.addEventListener("click", async () => {
          entry.discarded = true;
          draw();
          try { await api("DELETE", `/ai/proposals/${p.id}`); } catch { /* it expires anyway */ }
        });
        parts.push(err, h("div", { class: "pop-actions" }, no, yes));
      }
      card.replaceChildren(...parts);
    };
    draw();
    return card;
  }

  async function ask({ accountId = "", mailboxId = "", messageId = "", subject = "" } = {}) {
    if (!st.ai.available) {
      openDialog("Ask AI", (close) => h("div", null, h("p", null, st.ai.reason),
        h("div", { class: "form-actions" }, h("button", { type: "button", onclick: close }, "Close"))));
      return;
    }
    const scopes = await scopeOptions();
    const perm = st.ai.permissions || {};
    openDialog("Ask AI about your mail", (close) => {
      const history = h("div", { class: "ai-history", "aria-live": "polite" });
      const question = h("textarea", { name: "question", rows: "3", "aria-label": "Your question", maxlength: "2000",
        placeholder: perm.actions
          ? "Ask a question, or ask for a change. For example: When is the Acme invoice due? or: Tag all mail from my bank as finance"
          : "For example: When is the Acme invoice due? or: What did Anna ask me last week?" });
      const modelField = field({ label: "Model", name: "model", type: "select", value: st.ai.model, options: [[st.ai.model, `${st.ai.model} (default)`]] });
      modelOptions().then((opts) => {
        const sel = modelField.querySelector("select");
        const current = sel.value;
        sel.replaceChildren(...opts.map(([v, l]) => h("option", { value: v }, l)));
        sel.value = current;
      });
      const initial = mailboxId ? `m:${mailboxId}` : accountId ? `a:${accountId}` : "";
      const scopeField = field({ label: "Look in", name: "scope", type: "select", options: scopes.opts,
        value: scopes.opts.some(([v]) => v === initial) ? initial : "",
        help: scopes.limited ? "Limited by your AI settings (Account page)." : null });
      const useOpen = messageId ? field({ label: `About the message “${subject || "(no subject)"}”`, name: "use_open", type: "checkbox", value: true }) : null;
      const caps = [perm.actions && "change mail", perm.rules && "create rules", perm.actions && perm.delete && "delete mail"].filter(Boolean);

      const entryView = (e) => {
        e.close = close;
        const parts = [h("p", { class: "ai-q" }, icon("account-outline", { size: 18 }), e.question)];
        if (e.pending) {
          const visible = visibleAnswer(e.partial || "");
          if (visible) parts.push(h("p", { class: "ai-text" }, visible));
          parts.push(h("p", { class: "muted small" }, visible !== (e.partial || "").trim() ? "Preparing a proposal…"
            : e.partial ? "Writing…" : e.status ? e.status : e.thinking ? "The model is thinking…" : "Searching your mail and asking the model…"));
        } else if (e.error) {
          parts.push(h("p", { class: "result bad" }, e.error));
        } else {
          parts.push(h("p", { class: "ai-text" }, e.answer));
          if (e.proposal) parts.push(proposalCard(e));
          if (e.sources?.length) {
            parts.push(h("div", { class: "ai-sources" }, h("span", { class: "muted small" }, "Sources: "),
              e.sources.map((d, i) => h("button", { type: "button", class: "small", title: `${d.from_name || d.from_address}, ${fmtDateTime(d.date)}`,
                onclick: () => { close(); ctx.openMessage(d.id); } }, `[${d.ref || i + 1}] ${d.subject || "(no subject)"}`))));
          }
          parts.push(h("p", { class: "muted small" }, e.search === "tools"
            ? `The assistant searched your mail itself (${e.tool_calls || 0} ${e.tool_calls === 1 ? "search" : "searches"}).`
            : e.search === "semantic" ? "Messages found by meaning (semantic search) and by keywords." : "Messages found by keywords."));
          if (e.search_note) parts.push(h("p", { class: "small warn-text" }, e.search_note));
          parts.push(aiNote(e.model));
        }
        return h("div", { class: "ai-entry" }, parts);
      };
      const drawHistory = () => history.replaceChildren(...st.aiHistory.map(entryView));

      const form = h("form", null, history, formError(),
        h("div", { class: "field" }, question, h("span", { class: "error" })),
        h("div", { class: "grid-2" }, scopeField, modelField),
        useOpen,
        h("p", { class: "muted small mb" }, "Your question and the most relevant messages are sent to your organization's AI server. Only your own mail is used. ",
          caps.length ? `The assistant can propose to ${caps.length > 1 ? caps.slice(0, -1).join(", ") + " and " + caps[caps.length - 1] : caps[0]}; nothing changes until you confirm.` : "The assistant only answers questions."),
        h("div", { class: "form-actions" },
          iconButton("delete-outline", "Clear the conversation", () => { st.aiHistory = []; drawHistory(); }, { cls: "ghost" }),
          h("span", { class: "spacer" }),
          h("button", { type: "button", onclick: close }, "Close"),
          h("button", { type: "submit", class: "primary", "data-busy": "Asking…" }, "Ask")));
      question.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) form.requestSubmit(); });
      drawHistory();
      setTimeout(() => { question.focus(); history.lastChild?.scrollIntoView({ block: "nearest" }); }, 0);
      return bindForm(form, async (v) => {
        const q = question.value.trim();
        if (!q) throw new ApiError({ field: "question", detail: "Type a question." });
        const entry = { question: q, pending: true };
        st.aiHistory.push(entry);
        drawHistory();
        question.value = "";
        const body = { question: q, model: v.model, message_id: v.use_open ? messageId : "",
          account_id: v.scope.startsWith("a:") ? v.scope.slice(2) : "",
          mailbox_id: v.scope.startsWith("m:") ? v.scope.slice(2) : "",
          time_zone: Intl.DateTimeFormat().resolvedOptions().timeZone || "" };
        try {
          const onText = streamText((t, thinking) => {
            Object.assign(entry, { partial: t, thinking });
            drawHistory();
            history.lastChild?.scrollIntoView({ block: "nearest" });
          });
          const r = await apiStream("/ai/ask", body, (ev) => {
            if (ev.type === "status") { entry.status = ev.text; drawHistory(); }
            onText(ev);
          });
          Object.assign(entry, { pending: false, answer: r.answer, sources: r.sources || [], model: r.model, search: r.search, tool_calls: r.tool_calls,
            search_note: r.search_note, proposal: r.proposal || null });
        } catch (err) {
          Object.assign(entry, { pending: false, error: err.message });
        }
        drawHistory();
        history.lastChild?.scrollIntoView({ block: "nearest" });
      });
    }, "wide");
  }

  return { ask };
}

// aiSettingsCard is the AI section of the Account page: automatic tagging
// and which accounts and folders the AI may read.
export async function aiSettingsCard() {
  const [status, prefs, accounts, boxes] = await Promise.all([
    api("GET", "/ai/status").catch(() => ({ available: false, permissions: {} })),
    api("GET", "/me/prefs"), api("GET", "/mail/accounts"), api("GET", "/mail/mailboxes")]);
  const perm = status.permissions || {};
  const scope = { accounts: new Set(prefs.ai_scope?.accounts || []), mailboxes: new Set(prefs.ai_scope?.mailboxes || []) };
  const limited = scope.accounts.size + scope.mailboxes.size > 0;

  const autoTag = field({ label: "Tag new mail and set its importance automatically", name: "ai_auto_tag", type: "checkbox",
    value: prefs.ai_auto_tag, disabled: !perm.auto_tag,
    help: perm.auto_tag
      ? "The AI reads each new message as it arrives (in the folders it may read) and adds up to three tags and an importance. Older mail is not changed."
      : "Your administrator has turned automatic tagging off." });

  const mcpWrite = field({ label: "Let AI clients (MCP) change my mail", name: "mcp_write", type: "checkbox", value: prefs.mcp_write,
    help: "Outside AI clients you connected under AI clients (MCP) may then mark messages read or unread, tag them, move them and save draft replies. " +
      "They can never delete or send mail: drafts are only saved for you to send. Turn this off and they can only read." });

  const tree = h("div", { class: "scope-tree" });
  const mode = (v, label) => h("label", { class: "radio" }, h("input", { type: "radio", name: "scope_mode", value: v, checked: (v === "some") === limited }), label);
  const drawTree = (on) => {
    tree.hidden = !on;
    tree.replaceChildren(...accounts.map((a) => {
      const acc = h("input", { type: "checkbox", name: "acc", value: a.id, checked: scope.accounts.has(a.id) });
      const list = folderTree(boxes.filter((b) => b.account_id === a.id)).map(({ box, depth }) =>
        h("label", { class: "scope-folder", style: { paddingLeft: `${1.5 + depth}rem` } },
          h("input", { type: "checkbox", name: "box", value: box.id, checked: scope.mailboxes.has(box.id) || scope.accounts.has(a.id), disabled: scope.accounts.has(a.id) }),
          folderLabel(box)));
      acc.addEventListener("change", () => {
        if (acc.checked) scope.accounts.add(a.id); else scope.accounts.delete(a.id);
        drawTree(true);
      });
      return h("div", { class: "scope-account" }, h("label", { class: "scope-acc" }, acc, h("strong", null, a.name), h("span", { class: "muted small" }, " every folder")), list);
    }));
    tree.querySelectorAll('input[name="box"]').forEach((cb) => cb.addEventListener("change", () => {
      if (cb.checked) scope.mailboxes.add(cb.value); else scope.mailboxes.delete(cb.value);
    }));
  };

  const form = h("form", null, formError(),
    autoTag,
    mcpWrite,
    h("fieldset", { class: "field plain-fieldset" },
      h("legend", null, "What the AI may read"),
      mode("all", "All my mail"),
      mode("some", "Only the accounts and folders I choose"),
      tree,
      h("span", { class: "help" }, "Applies to Ask AI, summaries, automatic tagging and AI actions. Messages elsewhere are never sent to the AI server."),
      h("span", { class: "error" })),
    h("div", { class: "form-actions start" }, h("button", { type: "submit", class: "primary" }, "Save AI settings")));
  form.querySelectorAll('input[name="scope_mode"]').forEach((r) => r.addEventListener("change", () => drawTree(r.value === "some" && r.checked)));
  drawTree(limited);

  bindForm(form, async (v) => {
    const some = form.querySelector('input[name="scope_mode"]:checked').value === "some";
    const body = { ai_auto_tag: v.ai_auto_tag ?? prefs.ai_auto_tag, mcp_write: v.mcp_write ?? prefs.mcp_write, ai_scope: some
      ? { accounts: [...scope.accounts], mailboxes: [...scope.mailboxes].filter((id) => !scope.accounts.has(boxes.find((b) => b.id === id)?.account_id)) }
      : { accounts: [], mailboxes: [] } };
    if (some && !body.ai_scope.accounts.length && !body.ai_scope.mailboxes.length) {
      throw new ApiError({ detail: "Choose at least one account or folder, or allow all mail." });
    }
    await api("PUT", "/me/prefs", body);
    toast("AI settings saved.");
  });

  return h("section", { class: "card", id: "ai" },
    h("h2", null, icon("creation", { size: 22 }), "AI"),
    h("p", { class: "muted" }, status.available ? `Your organization's AI assistant (${status.model}).` : `The AI assistant is not available: ${status.reason}`),
    form);
}
