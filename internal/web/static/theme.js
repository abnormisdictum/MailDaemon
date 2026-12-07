// Applies the saved theme before the page paints, to avoid a flash.
// "system" (no attribute) follows the operating system setting.
(function () {
  try {
    var t = localStorage.getItem("theme");
    if (t === "light" || t === "dark") document.documentElement.dataset.theme = t;
  } catch (e) { /* storage unavailable: follow the system */ }
})();
