// The spam filter's settings, shown under the Spam heading of the Rules
// dialog. Every change is saved at once.
import { h, api, toast } from "../lib.js";
import { icon, confirmPopover } from "../ui.js";
import { plural } from "./util.js";

export const isSpamRule = (r) => (r.actions || []).some((a) => a.type === "spam" || a.type === "not_spam");

const WHAT = [
  ["junk", "Move it to the Junk folder"],
  ["keep", "Leave it where it is, marked as spam"],
  ["delete", "Delete it, also on the mail server"],
];

export const strictness = (threshold) => (threshold >= 95 ? "Careful" : threshold >= 85 ? "Normal" : threshold >= 70 ? "Strict" : "Very strict");

// spamSettings returns the settings box; it fills itself.
export function spamSettings() {
  const box = h("div", { class: "spam-box" }, h("p", { class: "muted small" }, "Loading…"));
  let s;

  async function save(changes) {
    try { s = await api("PUT", "/mail/spam", changes); } catch (e) { toast(e.message, "bad"); }
    draw();
  }

  const check = (key, label, help, disabled = false) => {
    const input = h("input", { type: "checkbox", checked: s[key] && !disabled, disabled });
    input.addEventListener("change", () => save({ [key]: input.checked }));
    return h("label", { class: "spam-check" }, input, h("span", null, label, h("span", { class: "muted small block" }, help)));
  };

  // The slider runs from careful to strict; the server's threshold runs the other way.
  function slider() {
    const input = h("input", { type: "range", min: "50", max: "99", value: String(149 - s.threshold), "aria-label": "How strict the filter is" });
    const text = h("span", { class: "muted small", "aria-live": "polite" });
    const say = () => {
      const t = 149 - Number(input.value);
      input.setAttribute("aria-valuetext", strictness(t));
      text.textContent = `${strictness(t)}: mail with a spam score of ${t} or more (of 100) is spam.`;
    };
    input.addEventListener("input", say);
    input.addEventListener("change", () => save({ threshold: 149 - Number(input.value) }));
    say();
    return h("div", { class: "spam-field" }, h("strong", null, "How strict"),
      h("div", { class: "spam-slider" }, h("span", { class: "small" }, "Careful"), input, h("span", { class: "small" }, "Strict")), text);
  }

  function what() {
    const select = h("select", { "aria-label": "What to do with spam" }, WHAT.map(([v, l]) => h("option", { value: v }, l)));
    select.value = s.action;
    select.addEventListener("change", () => {
      if (select.value !== "delete") { save({ action: select.value }); return; }
      select.value = s.action;
      confirmPopover(select, { title: "Delete spam at once?", danger: true, confirmLabel: "Delete spam",
        message: "Mail the filter takes for spam, and mail you mark as spam, is deleted for good, here and on the mail server. A mistake cannot be undone.",
        action: () => save({ action: "delete" }) });
    });
    return h("label", { class: "spam-field" }, h("strong", null, "What to do with spam"), select);
  }

  function learned() {
    const { spam, good } = s.learned;
    const forget = h("button", { type: "button", class: "small ghost", disabled: !spam && !good, onclick: () => confirmPopover(forget, {
      title: "Forget everything it learned?", danger: true, confirmLabel: "Forget",
      message: "The filter starts over. Your settings and spam rules stay.",
      action: async () => { await api("DELETE", "/mail/spam/learned"); s.learned = { spam: 0, good: 0 }; draw(); } }) }, "Forget");
    const few = Math.min(spam, good) < 10 ? " It judges by words once it knows 10 of each." : "";
    return h("p", { class: "spam-learned small" }, icon("creation", { size: 16 }),
      h("span", null, `Learned from ${plural(spam, "spam message")} and ${plural(good, "good message")}.${few}`), forget);
  }

  function draw() {
    const on = h("input", { type: "checkbox", class: "switch", checked: s.enabled, "aria-label": "Filter new mail for spam" });
    on.addEventListener("change", () => save({ enabled: on.checked }));
    box.replaceChildren(
      h("label", { class: "spam-on" }, on, h("strong", null, "Filter new mail for spam")),
      ...(s.enabled ? [
        h("div", { class: "grid-2" }, slider(), what()),
        check("mark_read", "Mark spam as read", "So it does not count as unread."),
        check("trust_known", "Trust people I wrote to", "Unless the sender's address looks forged."),
        check("learn_folders", "Learn from my folders", "From mail in Junk, and from mail you read and kept, after two days. It always learns from what you mark."),
        check("use_ai", "Ask the AI model when unsure", s.ai_available ? "Those messages and their notifications can take up to half a minute longer."
          : "AI is not available to you. The filter works without it.", !s.ai_available),
        learned(),
      ] : [h("p", { class: "muted small" }, "Spam rules still apply.")]));
  }

  api("GET", "/mail/spam").then((v) => { s = v; draw(); })
    .catch((e) => box.replaceChildren(h("p", { class: "result bad" }, e.message)));
  return box;
}
