// A small Markdown renderer for mail written in Markdown. It builds DOM
// nodes with h(), never HTML strings, so mail text can never inject markup.
// Images are shown as links: loading them would tell the sender the message
// was opened.
import { h } from "./lib.js";

// Query parameters that only track the reader (same list as the server's).
const TRACKING = new Set(("fbclid gclid dclid gbraid wbraid msclkid yclid twclid ttclid li_fat_id igshid mc_cid mc_eid " +
  "_hsenc _hsmi __hssc __hstc __hsfp hsctatracking mkt_tok vero_id vero_conv oly_anon_id oly_enc_id rb_clickid s_cid " +
  "wickedid _openstat ml_subscriber ml_subscriber_hash sc_cid ncid cmpid").split(" "));

// cleanLink allows web, mail and phone links and drops tracking parameters.
export function cleanLink(raw) {
  const s = raw.trim();
  if (/^(mailto|tel):/i.test(s)) return s;
  let u;
  try { u = new URL(s); } catch { return ""; }
  if (u.protocol !== "http:" && u.protocol !== "https:") return "";
  for (const k of [...u.searchParams.keys()]) {
    const l = k.toLowerCase();
    if (l.startsWith("utm_") || TRACKING.has(l)) u.searchParams.delete(k);
  }
  return u.toString();
}

function link(href, children) {
  const url = cleanLink(href);
  if (!url) return children;
  return h("a", { href: url, target: "_blank", rel: "noopener noreferrer", title: url }, children);
}

// looksLikeMarkdown guesses whether plain text was written in Markdown.
export function looksLikeMarkdown(text) {
  if (!text) return false;
  let score = 0;
  if (/^#{1,6} \S/m.test(text)) score += 2;
  if (/^```/m.test(text)) score += 2;
  if (/\[[^\]\n]+\]\((https?:|mailto:)[^)\s]+\)/.test(text)) score += 2;
  if (/^\s*\|?.*\|.*\n\s*\|?\s*:?-{3,}:?\s*\|/m.test(text)) score += 2;
  if (/(\*\*|__)\S[^*\n]*\S\1/.test(text)) score += 1;
  if (/`[^`\n]+`/.test(text)) score += 1;
  if ((text.match(/^\s*([-*+]|\d+\.) \S/gm) || []).length >= 2) score += 1;
  return score >= 3;
}

// ---- inline ----

const INLINE = [
  { re: /`([^`]+)`/, make: (m) => h("code", null, m[1]) },
  { re: /!\[([^\]]*)\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)/, make: (m) => link(m[2], `[image: ${m[1] || "untitled"}]`) },
  { re: /\[([^\]]+)\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)/, make: (m) => link(m[2], inline(m[1])) },
  { re: /<((?:https?|mailto):[^>\s]+)>/, make: (m) => link(m[1], m[1]) },
  { re: /(\*\*|__)(?=\S)([\s\S]*?\S)\1/, make: (m) => h("strong", null, inline(m[2])) },
  { re: /~~(?=\S)([\s\S]*?\S)~~/, make: (m) => h("del", null, inline(m[1])) },
  { re: /(^|[^\w*])\*(?=\S)([^*\n]*?\S)\*(?!\w)/, make: (m) => [m[1], h("em", null, inline(m[2]))] },
  { re: /(^|[^\w])_(?=\S)([^_\n]*?\S)_(?!\w)/, make: (m) => [m[1], h("em", null, inline(m[2]))] },
  { re: /\bhttps?:\/\/[^\s<>()]+[^\s<>().,;:!?'"]/, make: (m) => link(m[0], m[0]) },
];

function inline(text) {
  const out = [];
  let rest = text;
  while (rest) {
    let best = null;
    for (const p of INLINE) {
      const m = p.re.exec(rest);
      if (m && (!best || m.index < best.m.index)) best = { m, p };
    }
    if (!best) { out.push(rest); break; }
    if (best.m.index > 0) out.push(rest.slice(0, best.m.index));
    out.push(best.p.make(best.m));
    rest = rest.slice(best.m.index + best.m[0].length);
  }
  return out;
}

function withBreaks(lines) {
  const out = [];
  lines.forEach((l, i) => { if (i) out.push(h("br")); out.push(inline(l)); });
  return out;
}

// ---- blocks ----

const LIST = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/;
const HR = /^\s{0,3}([-*_])(\s*\1){2,}\s*$/;
const TABLE_SEP = /^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?\s*$/;

function cells(line) {
  return line.trim().replace(/^\|/, "").replace(/\|$/, "").split("|").map((c) => c.trim());
}

function blocks(lines, depth = 0) {
  const out = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) { i++; continue; }
    let m;
    if ((m = /^\s{0,3}(```|~~~)(.*)$/.exec(line))) {
      const fence = m[1];
      const code = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith(fence); i++) code.push(lines[i]);
      i++;
      out.push(h("pre", null, h("code", null, code.join("\n"))));
      continue;
    }
    if ((m = /^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$/.exec(line))) {
      out.push(h("h" + m[1].length, null, inline(m[2])));
      i++;
      continue;
    }
    if (HR.test(line)) { out.push(h("hr")); i++; continue; }
    if (/^\s{0,3}>/.test(line)) {
      const quoted = [];
      while (i < lines.length && /^\s{0,3}>/.test(lines[i])) quoted.push(lines[i++].replace(/^\s{0,3}> ?/, ""));
      out.push(h("blockquote", null, depth < 8 ? blocks(quoted, depth + 1) : quoted.join("\n")));
      continue;
    }
    if (line.includes("|") && i + 1 < lines.length && TABLE_SEP.test(lines[i + 1])) {
      const head = cells(line);
      const rows = [];
      for (i += 2; i < lines.length && lines[i].includes("|") && lines[i].trim(); i++) rows.push(cells(lines[i]));
      out.push(h("div", { class: "md-table" }, h("table", null,
        h("thead", null, h("tr", null, head.map((c) => h("th", null, inline(c))))),
        h("tbody", null, rows.map((r) => h("tr", null, head.map((_, j) => h("td", null, inline(r[j] || "")))))))));
      continue;
    }
    if ((m = LIST.exec(line))) {
      const ordered = /\d/.test(m[2]);
      const indent = m[1].length;
      const items = [];
      while (i < lines.length) {
        const lm = LIST.exec(lines[i]);
        if (lm && lm[1].length === indent && /\d/.test(lm[2]) === ordered) {
          items.push([lm[3]]);
          i++;
        } else if (items.length && lines[i].trim() && (/^\s/.test(lines[i]) && (!lm || lm[1].length > indent))) {
          items[items.length - 1].push(lines[i].replace(new RegExp(`^\\s{0,${indent + 4}}`), ""));
          i++;
        } else break;
      }
      const start = ordered ? parseInt(m[2], 10) : null;
      out.push(h(ordered ? "ol" : "ul", { start: start && start !== 1 ? String(start) : null },
        items.map((it) => h("li", null, it.length > 1 && depth < 8 ? blocks(it, depth + 1) : inline(it[0])))));
      continue;
    }
    const para = [];
    while (i < lines.length && lines[i].trim() && !/^\s{0,3}(#{1,6}\s|```|~~~|>)/.test(lines[i]) &&
      !(para.length && (LIST.test(lines[i]) || HR.test(lines[i])))) {
      para.push(lines[i++]);
    }
    if (!para.length) para.push(lines[i++]);
    out.push(h("p", null, withBreaks(para)));
  }
  return out;
}

// renderMarkdown returns a DOM element for Markdown text.
export function renderMarkdown(text) {
  return h("div", { class: "markdown" }, blocks(String(text).replace(/\r\n?/g, "\n").split("\n")));
}
