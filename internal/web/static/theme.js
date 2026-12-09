// Theme: light, dark or the system's, plus an accent colour from twenty tones.
// Loaded in <head>, so the saved choice is applied before the page paints.
// The same twenty tones, in the same order, are in the Android app.
//
// Light and dark come from the stylesheet (the data-theme attribute; none
// means follow the system). An accent replaces the stylesheet's accent
// variables, derived here for the current mode so that text in the accent
// colour is readable on every surface and text on a button is readable on its
// fill, whatever the tone: a pale yellow becomes a dark amber for links and
// stays pale yellow on buttons, with dark text on it.
(function (root) {
  "use strict";

  // [name, tone]. "Blue" is MailDaemon's own blue: the stylesheet's colours,
  // not derived ones.
  var ACCENTS = [
    ["Blue", "#2f6fde"], ["Sky", "#0288d1"], ["Cyan", "#0097a7"], ["Teal", "#00897b"], ["Green", "#2e7d32"],
    ["Lime", "#689f38"], ["Olive", "#827717"], ["Gold", "#c79100"], ["Amber", "#ffa000"], ["Orange", "#ef6c00"],
    ["Coral", "#f4511e"], ["Red", "#d32f2f"], ["Rose", "#e91e63"], ["Pink", "#ec407a"], ["Raspberry", "#ad1457"],
    ["Purple", "#8e24aa"], ["Violet", "#5e35b1"], ["Indigo", "#3949ab"], ["Brown", "#6d4c41"], ["Slate", "#546e7a"],
  ];
  var DEFAULT = "Blue";
  var VARS = ["--accent", "--accent-fill", "--accent-hover", "--accent-soft", "--on-accent", "--focus"];

  // Surfaces the accent is drawn on, as in the stylesheet.
  var SURFACES = {
    light: ["#ffffff", "#f6f7f9", "#f0f2f5"],
    dark: ["#181b21", "#0f1115", "#20242c"],
  };
  var DARK_TEXT = "#111418";

  function rgb(hex) {
    var n = parseInt(hex.slice(1), 16);
    return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
  }
  function hex(c) {
    return "#" + c.map(function (v) { return ("0" + Math.round(v).toString(16)).slice(-2); }).join("");
  }
  // mix returns a blended with b: t = 0 is a, t = 1 is b.
  function mix(a, b, t) {
    var x = rgb(a), y = rgb(b);
    return hex([0, 1, 2].map(function (i) { return x[i] + (y[i] - x[i]) * t; }));
  }
  function luminance(h) {
    var c = rgb(h).map(function (v) {
      v /= 255;
      return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
  }
  // contrast is the WCAG contrast ratio of two colours, 1 to 21.
  function contrast(a, b) {
    var x = luminance(a), y = luminance(b);
    return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
  }
  // onColor is the text colour, white or near black, that reads best on h.
  function onColor(h) {
    return contrast(h, "#ffffff") >= contrast(h, DARK_TEXT) ? "#ffffff" : DARK_TEXT;
  }
  // toward moves h towards target in small steps until pass(h) holds.
  function toward(h, target, pass) {
    for (var t = 0; t <= 1.0001; t += 0.02) {
      var c = mix(h, target, Math.min(t, 1));
      if (pass(c)) return c;
    }
    return target;
  }

  // derive returns the accent variables for a tone in light or dark mode.
  function derive(tone, dark) {
    var surfaces = SURFACES[dark ? "dark" : "light"];
    var base = surfaces[0];
    var soft = dark ? mix(base, tone, 0.2) : mix(base, tone, 0.12);
    var readable = function (c) {
      return surfaces.concat(soft).every(function (s) { return contrast(c, s) >= 4.5; });
    };
    // The text colour: the tone, moved only as far as it takes to read.
    var text = toward(tone, dark ? "#ffffff" : "#000000", readable);
    // The fill of buttons and switches: the tone itself, lightened on dark
    // surfaces only if it would not stand out from them.
    var fill = dark ? toward(tone, "#ffffff", function (c) { return contrast(c, base) >= 3; }) : tone;
    // Mid-tones such as teal or rose read poorly under both white and dark
    // text: move the fill just far enough that the better of the two works.
    var on = onColor(fill);
    if (contrast(on, fill) < 4.5) {
      fill = toward(fill, on === "#ffffff" ? "#000000" : "#ffffff", function (c) { return contrast(on, c) >= 4.5; });
    }
    // Hover moves away from the text colour, so the text reads better on it,
    // never worse: darker under white text, lighter under dark text.
    var hover = mix(fill, on === "#ffffff" ? "#000000" : "#ffffff", 0.14);
    var f = rgb(fill);
    return {
      "--accent": text,
      "--accent-fill": fill,
      "--accent-hover": hover,
      "--accent-soft": soft,
      "--on-accent": on,
      "--focus": "0 0 0 3px rgba(" + f.join(", ") + ", " + (dark ? 0.5 : 0.4) + ")",
    };
  }

  function stored(key) {
    try { return root.localStorage.getItem(key); } catch (e) { return null; }
  }
  function store(key, value) {
    try { root.localStorage.setItem(key, value); } catch (e) { /* storage unavailable */ }
  }

  function getMode() {
    var m = root.document.documentElement.dataset.theme;
    return m === "light" || m === "dark" ? m : "system";
  }
  function isDark() {
    var m = getMode();
    if (m !== "system") return m === "dark";
    return !!(root.matchMedia && root.matchMedia("(prefers-color-scheme: dark)").matches);
  }
  function getAccent() {
    var n = stored("accent");
    return ACCENTS.some(function (a) { return a[0] === n; }) ? n : DEFAULT;
  }

  // apply sets the accent variables for the saved accent and the current mode.
  function apply() {
    var style = root.document.documentElement.style;
    var name = getAccent();
    if (name === DEFAULT) {
      VARS.forEach(function (v) { style.removeProperty(v); });
      return;
    }
    var tone = ACCENTS.filter(function (a) { return a[0] === name; })[0][1];
    var vars = derive(tone, isDark());
    VARS.forEach(function (v) { style.setProperty(v, vars[v]); });
  }

  function setMode(m) {
    var el = root.document.documentElement;
    if (m === "light" || m === "dark") el.dataset.theme = m;
    else { delete el.dataset.theme; m = "system"; }
    store("theme", m);
    apply();
  }
  function setAccent(name) {
    store("accent", ACCENTS.some(function (a) { return a[0] === name; }) ? name : DEFAULT);
    apply();
  }

  var api = {
    accents: ACCENTS, defaultAccent: DEFAULT,
    getMode: getMode, setMode: setMode, getAccent: getAccent, setAccent: setAccent,
    derive: derive, onColor: onColor, contrast: contrast, surfaces: SURFACES,
  };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (!root.document) return;
  root.mdTheme = api;

  var saved = stored("theme");
  if (saved === "light" || saved === "dark") root.document.documentElement.dataset.theme = saved;
  apply();
  // In "system" mode the accent has to follow the system between light and dark.
  if (root.matchMedia) {
    var q = root.matchMedia("(prefers-color-scheme: dark)");
    var again = function () { if (getMode() === "system") apply(); };
    if (q.addEventListener) q.addEventListener("change", again);
    else if (q.addListener) q.addListener(again);
  }
})(typeof window !== "undefined" ? window : { document: null });
