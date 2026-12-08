// Writing mail: new messages, replies and forwards, with an AI draft.
import { h, api, apiStream, streamText, toast, field, bindForm, formError, openDialog, fmtDateTime } from "../lib.js";
import { icon, iconButton } from "../ui.js";
import { addrs, fmtSize, quote, toBase64 } from "./util.js";

export function composer(ctx) {
  const { st } = ctx;

  function replyDraft(m, all) {
    const own = new Set(st.accounts.map((a) => a.email.toLowerCase()));
    const pick = (f) => (m.addresses || []).filter((a) => a.field === f && a.address);
    const fmt = (a) => (a.name ? `"${a.name.replace(/"/g, "")}" <${a.address}>` : a.address);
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

  // full returns the whole message, loading it when only a list summary is at hand.
  const full = async (m) => (m.parts ? m : api("GET", `/mail/messages/${m.id}`));

  async function reply(m, all) {
    compose(replyDraft(await full(m), all));
  }

  async function forward(summary) {
    const m = await full(summary);
    const atts = (m.parts || []).filter((p) => !p.multipart && p.path !== "" && (p.disposition === "attachment" || p.filename));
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

  function aiDraftRow(sourceID, body) {
    const quoted = body.value;
    const instr = h("input", { type: "text", placeholder: "Optional: what should the reply say? For example: accept, and suggest Tuesday instead",
      "aria-label": "Instruction for the AI draft", maxlength: "1000" });
    const out = h("span", { class: "muted small" });
    const btn = h("button", { type: "button", class: "small", onclick: async () => {
      btn.disabled = true;
      out.textContent = "Writing a draft…";
      try {
        const r = await apiStream("/ai/draft", { message_id: sourceID, instruction: instr.value }, streamText((t, thinking) => {
          if (thinking) { out.textContent = "The model is thinking…"; return; }
          body.value = t + "\n" + quoted;
          out.textContent = "Writing a draft…";
        }));
        body.value = r.body + "\n" + quoted;
        out.textContent = `Draft written by AI (${r.model}). Read it before sending.`;
        body.focus();
      } catch (err) {
        out.textContent = err.message;
      } finally {
        btn.disabled = false;
      }
    } }, icon("creation", { size: 18 }), "Draft with AI");
    return h("div", { class: "field" }, h("label", null, "AI draft"), h("div", { class: "ai-draft" }, instr, btn), out);
  }

  function compose(draft) {
    const attachments = [...(draft.attachments || [])];
    openDialog(draft.in_reply_to ? "Reply" : "New message", (close) => {
      const attList = h("div", { class: "att-list" });
      const drawAtts = () => attList.replaceChildren(...attachments.map((a, i) => h("span", { class: "badge att" },
        icon("attachment", { size: 14 }), `${a.filename} (${fmtSize(Math.floor(a.data.length * 3 / 4))})`,
        iconButton("close", `Remove ${a.filename}`, () => { attachments.splice(i, 1); drawAtts(); }, { size: 14, cls: "ghost tiny" }))));
      const fileInput = h("input", { type: "file", multiple: true, class: "visually-hidden", id: "compose-files" });
      fileInput.addEventListener("change", async () => {
        for (const f of fileInput.files) attachments.push({ filename: f.name, content_type: f.type, data: await toBase64(f) });
        fileInput.value = "";
        drawAtts();
      });
      const body = h("textarea", { name: "body", rows: "12", class: "compose-body", "aria-label": "Message text" });
      body.value = draft.body || "";
      const form = h("form", null,
        formError(),
        field({ label: "From", name: "account_id", type: "select", value: draft.account_id || st.accounts[0]?.id,
          options: st.accounts.map((a) => [a.id, `${a.sender_name ? a.sender_name + " " : ""}<${a.email}> (${a.name})`]) }),
        field({ label: "To", name: "to", value: draft.to, placeholder: "name@example.com, other@example.com" }),
        h("div", { class: "grid-2" },
          field({ label: "Cc", name: "cc", value: draft.cc }),
          field({ label: "Bcc", name: "bcc", value: draft.bcc, help: "Bcc recipients are hidden from everyone else." })),
        field({ label: "Subject", name: "subject", value: draft.subject, maxlength: 900 }),
        draft.source_id && st.ai.available ? aiDraftRow(draft.source_id, body) : null,
        h("div", { class: "field" }, body, h("span", { class: "error" })),
        h("div", { class: "toolbar mb" },
          h("label", { for: "compose-files", class: "btn small" }, icon("attachment", { size: 18 }), "Attach files"), fileInput,
          h("span", { class: "muted small" }, "Up to 25 MB in total."), attList),
        h("div", { class: "form-actions" },
          h("button", { type: "button", onclick: close }, icon("delete-outline", { size: 18 }), "Discard"),
          h("button", { type: "submit", class: "primary", "data-busy": "Sending…" }, icon("send-outline", { size: 18 }), "Send")));
      drawAtts();
      setTimeout(() => (draft.to ? body : form.elements.to).focus(), 0);
      return bindForm(form, async (v) => {
        const r = await api("POST", "/mail/send", {
          account_id: v.account_id, to: v.to, cc: v.cc, bcc: v.bcc, subject: v.subject, body: body.value,
          in_reply_to: draft.in_reply_to || "", references: draft.references || "", attachments,
        });
        close();
        toast(r.warning || `Message sent. A copy is in “${r.saved_in}”.`);
        await ctx.reload();
      });
    }, "wide");
  }

  return { compose, reply, forward };
}
