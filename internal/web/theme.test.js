// Checks the accent colours of static/theme.js: every tone must give
// readable links and button text in light and dark mode. Run by the Go test
// TestThemeScript (node theme.test.js).
"use strict";
const assert = require("node:assert/strict");
const t = require("./static/theme.js");

assert.equal(t.accents.length, 20, "twenty accents");
assert.equal(new Set(t.accents.map((a) => a[0])).size, 20, "names are unique");
assert.equal(new Set(t.accents.map((a) => a[1])).size, 20, "tones are unique");

const failures = [];
for (const [name, tone] of t.accents) {
  for (const dark of [false, true]) {
    const v = t.derive(tone, dark);
    const where = `${name} ${dark ? "dark" : "light"}`;
    const surfaces = t.surfaces[dark ? "dark" : "light"].concat(v["--accent-soft"]);
    for (const s of surfaces) {
      const c = t.contrast(v["--accent"], s);
      if (c < 4.5) failures.push(`${where}: accent text on ${s} is ${c.toFixed(2)}:1`);
    }
    const on = t.contrast(v["--on-accent"], v["--accent-fill"]);
    if (on < 4.5) failures.push(`${where}: button text on ${v["--accent-fill"]} is ${on.toFixed(2)}:1`);
    const onHover = t.contrast(v["--on-accent"], v["--accent-hover"]);
    if (onHover < 4.5) failures.push(`${where}: button text on hover ${v["--accent-hover"]} is ${onHover.toFixed(2)}:1`);
    if (v["--accent-hover"] === v["--accent-fill"]) failures.push(`${where}: hover looks like rest`);
    const edge = t.contrast(v["--accent"], t.surfaces[dark ? "dark" : "light"][0]);
    if (edge < 3) failures.push(`${where}: outline is ${edge.toFixed(2)}:1`);
    for (const k of ["--accent", "--accent-fill", "--accent-hover", "--accent-soft", "--on-accent"]) {
      assert.match(v[k], /^#[0-9a-f]{6}$/, `${where} ${k}`);
    }
    assert.match(v["--focus"], /^0 0 0 3px rgba\(\d+, \d+, \d+, 0\.\d+\)$/);
  }
}
assert.deepEqual(failures, [], "\n" + failures.join("\n"));

// A tone that already reads well is left alone: no needless muting.
assert.equal(t.derive("#1b5e20", false)["--accent"], "#1b5e20");
// A mid-tone is darkened on buttons only as far as the text needs.
const teal = t.derive("#00897b", false);
assert.notEqual(teal["--accent-fill"], "#00897b");
assert.ok(t.contrast(teal["--on-accent"], teal["--accent-fill"]) >= 4.5);
// A pale tone keeps its colour on buttons and gets dark text there.
const amber = t.derive("#ffa000", false);
assert.equal(amber["--accent-fill"], "#ffa000");
assert.equal(amber["--on-accent"], "#111418");
console.log("theme ok");
