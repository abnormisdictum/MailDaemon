package safehtml

import (
	"strings"
	"testing"
)

func proxy(u, kind string) string { return "/proxy?" + kind + "=" + u }
func cid(id string) string        { return "/part/" + id }

func TestDangerousMarkupRemoved(t *testing.T) {
	in := `<html><head><title>T</title><meta http-equiv="refresh" content="0;url=https://evil.test">
<base href="https://evil.test/"><script>alert(1)</script></head>
<body onload="alert(2)" bgcolor="#fff"><p onclick="x()" style="color:red">Hi <b>there</b></p>
<a href="javascript:alert(3)">js</a><a href=" JaVaScRiPt:alert(4)">js2</a>
<img src=x onerror=alert(5)><svg><script>alert(6)</script><a xlink:href="javascript:1">s</a></svg>
<iframe src="https://evil.test"></iframe><object data="x"></object><form action="https://evil.test"><input name=p><button>Go</button></form>
<math><mi xlink:href="javascript:1">m</mi></math><style>p{color:blue}</style>
<scr<script>ipt>alert(7)</script><<b>x</b>
<div style="background:url(javascript:alert(8)); width: expression(alert(9)); -moz-binding:url(x)">d</div>
<noscript><img src=https://evil.test/n.png></noscript><template><img src=x></template>
<a href="data:text/html,<script>alert(1)</script>">data</a>`
	r := Sanitize(in, Options{})
	out := strings.ToLower(r.Body + r.Styles)
	for _, bad := range []string{"<script", "onload", "onclick", "onerror", "javascript", "<svg", "<iframe",
		"<object", "<form", "<input", "<button", "<math", "<meta", "<base", "<title", "expression", "binding", "evil", "data:text", "<noscript", "<template", "alert(1)", "alert(2)", "alert(3)", "alert(5)", "alert(6)", "alert(8)"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, r.Body)
		}
	}
	for _, good := range []string{"<b>there</b>", `style="color:red"`, `bgcolor="#fff"`, "p{color:blue}", "&lt;", ">d</div>"} {
		if !strings.Contains(r.Body+r.Styles, good) {
			t.Errorf("output lacks %q:\n%s", good, r.Body)
		}
	}
}

func TestRemoteResources(t *testing.T) {
	in := `<img src="https://cdn.test/logo.png" width="200" alt="Logo">
<img src="cid:part1@x"><table background="https://cdn.test/bg.jpg"><tr><td>x</td></tr></table>
<link rel="stylesheet" href="https://cdn.test/s.css"><link rel="preconnect" href="https://cdn.test">
<style>@import url(https://cdn.test/i.css); .a{background:url('https://cdn.test/a.png')}
@media (max-width:600px){.b{background-image:url(https://cdn.test/mobile.png)}}
@font-face{font-family:x;src:url(https://cdn.test/f.woff)} .c{background:image-set("https://cdn.test/1.png" 1x)}</style>
<img srcset="https://cdn.test/2x.png 2x" src="data:image/png;base64,AAAA">`

	blocked := Sanitize(in, Options{CID: cid})
	if strings.Contains(blocked.Body+blocked.Styles, "cdn.test") {
		t.Errorf("blocked output loads remote content:\n%s\n%s", blocked.Body, blocked.Styles)
	}
	if blocked.Remote < 6 || !strings.Contains(blocked.Body, `src="/part/part1@x"`) || !strings.Contains(blocked.Body, "data:image/png") {
		t.Errorf("blocked: remote=%d\n%s", blocked.Remote, blocked.Body)
	}

	shown := Sanitize(in, Options{External: true, Proxy: proxy, CID: cid})
	all := shown.Body + shown.Styles
	for _, want := range []string{`src="/proxy?image=https://cdn.test/logo.png"`, `background="/proxy?image=https://cdn.test/bg.jpg"`,
		`@import url("/proxy?css=https://cdn.test/s.css")`, `url("/proxy?image=https://cdn.test/a.png")`} {
		if !strings.Contains(all, want) {
			t.Errorf("shown output lacks %q:\n%s", want, all)
		}
	}
	// Conditional and density-dependent resources never load; fonts and
	// @import inside style sheets neither.
	for _, never := range []string{"mobile.png", "f.woff", "i.css", "1.png", "2x.png", "srcset", "preconnect"} {
		if strings.Contains(all, never) {
			t.Errorf("shown output contains %q:\n%s", never, all)
		}
	}
}

func TestTrackingRemoved(t *testing.T) {
	in := `<img src="https://t.test/a.gif" width="1" height="1">
<img src="https://t.test/b.gif" style="display:none">
<img src="https://list.test/track/open.php?u=1">
<img src="https://ok.test/photo.jpg" style="min-width:0; width:300px">
<a href="https://shop.test/p?id=5&utm_source=nl&utm_medium=email&fbclid=abc&mc_eid=9">Buy</a>`
	r := Sanitize(in, Options{External: true, Proxy: proxy})
	if r.Trackers != 3 || r.Remote != 1 {
		t.Errorf("trackers=%d remote=%d\n%s", r.Trackers, r.Remote, r.Body)
	}
	if strings.Contains(r.Body, "t.test") || strings.Contains(r.Body, "track/open") || !strings.Contains(r.Body, "photo.jpg") {
		t.Errorf("body:\n%s", r.Body)
	}
	if !strings.Contains(r.Body, `href="https://shop.test/p?id=5"`) || !strings.Contains(r.Body, `rel="noopener noreferrer"`) || !strings.Contains(r.Body, `target="_blank"`) {
		t.Errorf("link not cleaned:\n%s", r.Body)
	}
}

func TestStyleCannotEscape(t *testing.T) {
	r := Sanitize(`<style>p{content:"</style><script>alert(1)</script>"} q{color:red}</style>`, Options{})
	if strings.Contains(r.Styles, "<") {
		t.Errorf("style sheet can close its element: %s", r.Styles)
	}
	r = Sanitize(`<p style="font-family:'a&quot;onmouseover=alert(1)'">x</p>`, Options{})
	if strings.Contains(r.Body, `"onmouseover`) {
		t.Errorf("attribute escaped its quotes: %s", r.Body)
	}
}

func FuzzSanitize(f *testing.F) {
	f.Add(`<p style="background:url(http://x)">a<script>b</script><img src=cid:x></p>`)
	f.Add(`<svg><svg></svg><script>x</script></svg><style>@media x{a{b:url(c)}}</style>`)
	f.Fuzz(func(t *testing.T, in string) {
		r := Sanitize(in, Options{External: true, Proxy: proxy, CID: cid})
		low := strings.ToLower(r.Body)
		if strings.Contains(low, "<script") || strings.Contains(low, "<svg") || strings.Contains(low, "<iframe") ||
			strings.Contains(strings.ToLower(r.Styles), "</style") {
			t.Fatalf("unsafe output for %q:\n%s\n%s", in, r.Body, r.Styles)
		}
		for _, attr := range strings.Fields(low) {
			if strings.HasPrefix(attr, "on") && strings.Contains(attr, "=") && strings.Contains(low, "<") {
				// An event handler attribute can only appear inside a tag we
				// wrote, and we never write one.
				if strings.Contains(r.Body, " "+attr) && isEventAttr(attr) {
					t.Fatalf("event handler in output for %q:\n%s", in, r.Body)
				}
			}
		}
	})
}

func isEventAttr(a string) bool {
	name, _, _ := strings.Cut(a, "=")
	return len(name) > 2 && !strings.ContainsAny(name, `"'&;`)
}

func TestViewportUnitsFixed(t *testing.T) {
	r := Sanitize(`<style>.w{min-height:100vh;height:calc(50dvh - 10px)} .k{width:20vw;margin:1.5vh} a1vh{x:y} .vh{color:red}</style><div style="height:100vh">x</div>`, Options{})
	for _, bad := range []string{"100vh", "50dvh", "1.5vh"} {
		if strings.Contains(r.Styles+r.Body, bad) {
			t.Errorf("viewport unit left: %s\n%s", bad, r.Styles+r.Body)
		}
	}
	for _, good := range []string{"calc(100 * 8px)", "calc(1.5 * 8px)", "20vw", "a1vh", ".vh{color:red}"} {
		if !strings.Contains(r.Styles+r.Body, good) {
			t.Errorf("missing %q:\n%s", good, r.Styles+r.Body)
		}
	}
}
