package web

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

func renderText(src string) string {
	out, _ := renderMarkdown(src, func(dest string) (string, bool) {
		if dest == "ok.svg" {
			return "data:image/svg+xml;base64,AAAA", true
		}
		return "", false
	})
	return out
}

func TestMarkdown(t *testing.T) {
	link := func(u, label string) string {
		return `<a href="` + u + `" title="` + u + `" target="_blank" rel="noopener noreferrer">` + label + `</a>`
	}
	for _, tc := range []struct{ name, in, want string }{
		{"front matter is hidden", "---\nid: x\noptions:\n  - a=b\nrevision: 2\n---\nBody", "<p>Body</p>"},
		{"a card that opens with rules is not hidden", "---\nRead this before you answer.\n---\nBody", "<hr><p>Read this before you answer.</p><hr><p>Body</p>"},
		{"paragraphs join wrapped lines", "one\ntwo\n\nthree", "<p>one\ntwo</p><p>three</p>"},
		{"headings start below the title", "# Big\n### Small", "<h2>Big</h2><h4>Small</h4>"},
		{"emphasis", "**bold**, *em*, __also__, _so_, ~~gone~~", "<p><strong>bold</strong>, <em>em</em>, <strong>also</strong>, <em>so</em>, <del>gone</del></p>"},
		{"underscores inside words", "set card_snapshot_root now", "<p>set card_snapshot_root now</p>"},
		{"unclosed emphasis", "2 * 3 and **open", "<p>2 * 3 and **open</p>"},
		{"code spans keep markup as text", "run `a **b** <i>` now", "<p>run <code>a **b** &lt;i&gt;</code> now</p>"},
		{"escapes", `\*not em\*`, "<p>*not em*</p>"},
		{"fenced code", "```sh\necho <hi>\n# not a heading\n```\nafter", "<pre><code>echo &lt;hi&gt;\n# not a heading</code></pre><p>after</p>"},
		{"web link", "see [CI #9](https://ci.example/9) now", "<p>see " + link("https://ci.example/9", "CI #9") + " now</p>"},
		{"bare link", "see https://ci.example/9.", "<p>see " + link("https://ci.example/9", "https://ci.example/9") + ".</p>"},
		{"angle link", "<https://ci.example/9>", "<p>" + link("https://ci.example/9", "https://ci.example/9") + "</p>"},
		{"script link is text", "[click](javascript:alert(1))", "<p>click (javascript:alert(1))</p>"},
		{"file link is text", "[notes](file:///etc/hosts)", "<p>notes (file:///etc/hosts)</p>"},
		{"figure", "![A plan](ok.svg)", `<figure><img src="data:image/svg+xml;base64,AAAA" alt="A plan"></figure>`},
		{"missing figure", "![A plan](gone.svg)", `<span class="missing">Figure unavailable: A plan</span>`},
		{"remote image is not loaded", "![pixel](https://evil.example/p.png)", `<span class="missing">Figure unavailable: pixel (https://evil.example/p.png)</span>`},
		{"quote", "> careful\n> now", "<blockquote><p>careful\nnow</p></blockquote>"},
		{"rule", "a\n\n---\n\nb", "<p>a</p><hr><p>b</p>"},
		{"list", "- one\n- two\n  continued\n- three", "<ul><li>one</li><li>two\ncontinued</li><li>three</li></ul>"},
		{"nested list", "1. one\n   - inner\n2. two", "<ol><li>one<ul><li>inner</li></ul></li><li>two</li></ol>"},
		{"ordered start", "3. three\n4. four", `<ol start="3"><li>three</li><li>four</li></ol>`},
		{"task list", "- [ ] todo\n- [x] done", "<ul><li>☐ todo</li><li>☑ done</li></ul>"},
		{"list after a paragraph", "Steps:\n- one", "<p>Steps:</p><ul><li>one</li></ul>"},
		{"table", "| A | B |\n| --- | ---: |\n| `x|y` | 2 \\| 3 |", `<div class="table"><table><thead><tr><th>A</th><th class="right">B</th></tr></thead><tbody><tr><td><code>x|y</code></td><td class="right">2 | 3</td></tr></tbody></table></div>`},
		{"a row with extra cells keeps them", "| A |\n| --- |\n| 1 | and this |", `<div class="table"><table><thead><tr><th>A</th></tr></thead><tbody><tr><td>1</td><td>and this</td></tr></tbody></table></div>`},
		{"line break tag", "one<br>two<BR/>three", "<p>one<br>two<br>three</p>"},
		{"details on one line", "<details><summary>More **here**</summary>\n\n- a\n\n</details>\nafter", "<details><summary>More <strong>here</strong></summary><ul><li>a</li></ul></details><p>after</p>"},
		{"details with summary on the next line", "<details>\n<summary>What the tests prove</summary>\n\nAll pass.\n</details>", "<details><summary>What the tests prove</summary><p>All pass.</p></details>"},
		{"open details, attributes dropped", `<details open onclick="alert(1)"><summary class="x">S</summary>b</details>`, "<details open><summary>S</summary><p>b</p></details>"},
		{"nested details", "<details><summary>a</summary>\n<details><summary>b</summary>\ninner\n</details>\nouter\n</details>", "<details><summary>a</summary><details><summary>b</summary><p>inner</p></details><p>outer</p></details>"},
		// An unclosed section is not folded: it would take the rest of the card with it.
		{"unclosed details", "<details><summary>a</summary>\nrest", "<p><strong>a</strong></p><p>rest</p>"},
		{"unclosed details without a summary", "<details>\nrest\n\nWARNING: the database is dropped first.", "<p>rest</p><p>WARNING: the database is dropped first.</p>"},
		{"closed details inside unclosed details", "<details><summary>a</summary>\n<details><summary>b</summary>\ninner\n</details>\nafter", "<p><strong>a</strong></p><details><summary>b</summary><p>inner</p></details><p>after</p>"},
		{"a closing tag inside code", "<details><summary>a</summary>\n```\n</details>\n```\nstill inside\n</details>", "<details><summary>a</summary><pre><code>&lt;/details&gt;</code></pre><p>still inside</p></details>"},
		{"details without a summary", "<details>\nbody\n</details>", "<details><summary>Details</summary><p>body</p></details>"},
		{"other raw HTML is text", `<b onmouseover="alert(1)">hi</b>`, "<p>&lt;b onmouseover=&#34;alert(1)&#34;&gt;hi&lt;/b&gt;</p>"},
		{"html comments are shown", "<!-- also delete the bucket -->", "<p>&lt;!-- also delete the bucket --&gt;</p>"},
		{"invisible characters are marked", "pay \u202eno one\x1b[2J", "<p>pay ?no one?[2J</p>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderText(tc.in); got != tc.want {
				t.Fatalf("render(%q)\n got %s\nwant %s", tc.in, got, tc.want)
			}
		})
	}
}

// allowedTag matches every tag the renderer may write, attributes included.
var allowedTag = regexp.MustCompile(`^(</?(p|h[2-6]|strong|em|del|code|pre|ul|ol|li|blockquote|table|thead|tbody|tr|details|summary|figure|a|span|div|th|td)>|<(hr|br)>|<details open>|<ol start="-?[0-9]+">|<t[hd] class="(center|right)">|<div class="table">|<span class="missing">|<img src="data:image/svg\+xml;base64,AAAA" alt="[^"<>]*">|<a href="https?://[^"<>]*" title="https?://[^"<>]*" target="_blank" rel="noopener noreferrer">)$`)

func onlyAllowedTags(t *testing.T, src, out string) {
	t.Helper()
	for rest := out; ; {
		start := strings.IndexByte(rest, '<')
		if start < 0 {
			return
		}
		end := strings.IndexByte(rest[start:], '>')
		if end < 0 {
			t.Fatalf("unterminated tag in output for %q:\n%s", src, out)
		}
		if tag := rest[start : start+end+1]; !allowedTag.MatchString(tag) {
			t.Fatalf("output for %q contains %q:\n%s", src, tag, out)
		}
		rest = rest[start+end+1:]
	}
}

var hostileCards = []string{
	`<script>alert(1)</script>`,
	`<img src=x onerror=alert(1)>`,
	`<svg onload=alert(1)>`,
	`![x" onerror="alert(1)](ok.svg)`,
	`![<script>alert(1)</script>](gone.svg)`,
	`[x](https://a.example/"onmouseover="alert(1))`,
	`[<img src=x onerror=alert(1)>](https://a.example/)`,
	`https://a.example/"><script>alert(1)</script>`,
	`<details><summary><script>alert(1)</script></summary><iframe src=//evil></details>`,
	"| <script>alert(1)</script> | b |\n| --- | --- |\n| <style>*{display:none}</style> | `<i>` |",
	"```\"><script>alert(1)</script>\n</code></pre><script>alert(1)</script>\n```",
	"# <script>alert(1)</script>",
	"> <meta http-equiv=refresh content='0;url=//evil'>",
	"- <form action=//evil><button>Send</button></form>",
	"**<object data=x>** _<embed src=x>_ ~~<base href=//evil>~~",
	`[a](data:text/html,<script>alert(1)</script>)`,
}

func TestCardTextNeverBecomesMarkup(t *testing.T) {
	for _, src := range hostileCards {
		onlyAllowedTags(t, src, renderText(src))
	}
}

func FuzzCardTextNeverBecomesMarkup(f *testing.F) {
	for _, src := range hostileCards {
		f.Add(src)
	}
	f.Fuzz(func(t *testing.T, src string) { onlyAllowedTags(t, src, renderText(src)) })
}

func TestRenderingIsBounded(t *testing.T) {
	for _, src := range []string{
		strings.Repeat(">", maxCardFileBytes),
		strings.Repeat("<details>\n", maxCardFileBytes/10),
		strings.Repeat("[", maxCardFileBytes),
		strings.Repeat("**a ", maxCardFileBytes/4),
		strings.Repeat("- a\n  ", maxCardFileBytes/6),
	} {
		start, startCPU := time.Now(), cpuTime()
		renderText(src)
		if used, took := cpuTime()-startCPU, time.Since(start); used > 20*time.Second || took > 3*time.Minute {
			t.Fatalf("rendering %.20q… used %v CPU in %v", src, used, took)
		}
	}
}

func item(artifact string) operator.Item { return operator.Item{Artifact: artifact} }

// Safety: file reads stay inside the card's own snapshot folder.

func TestOnlySnapshotCardsAreOpened(t *testing.T) {
	f := newFixture(t)
	root := filepath.Join(f.root, "card-snapshots")
	good := f.snapshot("s1", "inside\n", nil)
	if got := drawCard(root, item(good)); !strings.Contains(got.HTML, "inside") || got.Note != "" {
		t.Fatalf("a snapshot card was not drawn: %+v", got)
	}
	outside := filepath.Join(t.TempDir(), "secret.md")
	f.write(outside, "do not show me\n")
	f.write(filepath.Join(f.root, "loose.md"), "do not show me\n")
	f.write(filepath.Join(root, "flat.md"), "do not show me\n")
	f.write(filepath.Join(root, "s1", "binding.json"), "do not show me\n")
	nested := filepath.Join(root, "s1", "deeper")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(nested, "card.md"), "do not show me\n")
	for _, artifact := range []string{
		outside,
		filepath.Join(f.root, "loose.md"),
		filepath.Join(root, "flat.md"),
		filepath.Join(root, "s1", "binding.json"),
		filepath.Join(nested, "card.md"),
		root + "/s1/../../loose.md",
		"card.md",
		"card-snapshots/s1/card.md",
		"https://example.com/card.md",
	} {
		got := drawCard(root, item(artifact))
		if got.HTML != "" || !strings.Contains(got.Note, "not a card snapshot") || strings.Contains(got.Note, "do not show me") {
			t.Errorf("%s: %+v", artifact, got)
		}
	}
}

func TestSymlinksOutOfTheSnapshotAreRefused(t *testing.T) {
	f := newFixture(t)
	root := filepath.Join(f.root, "card-snapshots")
	away := t.TempDir()
	f.write(filepath.Join(away, "card.md"), "do not show me\n")
	f.write(filepath.Join(away, "secret.svg"), figureSVG)

	linkedCard := filepath.Join(root, "s1", "card.md")
	if err := os.MkdirAll(filepath.Dir(linkedCard), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(away, "card.md"), linkedCard); err != nil {
		t.Fatal(err)
	}
	if got := drawCard(root, item(linkedCard)); got.HTML != "" || !strings.Contains(got.Note, "not a regular file") {
		t.Fatalf("a symlinked card file: %+v", got)
	}

	if err := os.Symlink(away, filepath.Join(root, "s2")); err != nil {
		t.Fatal(err)
	}
	if got := drawCard(root, item(filepath.Join(root, "s2", "card.md"))); got.HTML != "" || strings.Contains(got.Note, "do not show me") {
		t.Fatalf("a symlinked snapshot folder: %+v", got)
	}

	card := f.snapshot("s3", "![a](link.svg)\n", nil)
	if err := os.Symlink(filepath.Join(away, "secret.svg"), filepath.Join(root, "s3", "link.svg")); err != nil {
		t.Fatal(err)
	}
	if got := drawCard(root, item(card)); strings.Contains(got.HTML, "data:") || !strings.Contains(got.HTML, "Figure unavailable") {
		t.Fatalf("a symlinked figure: %+v", got)
	}
}

func TestFiguresComeOnlyFromTheCardFolder(t *testing.T) {
	f := newFixture(t)
	root := filepath.Join(f.root, "card-snapshots")
	f.snapshot("other", "x", map[string]string{"other.svg": figureSVG})
	f.write(filepath.Join(root, "up.svg"), figureSVG)
	for _, dest := range []string{"../up.svg", "../other/other.svg", filepath.Join(root, "up.svg"), "file://" + filepath.Join(root, "up.svg"), "https://example.com/a.svg", "data:image/svg+xml,<svg/>"} {
		card := f.snapshot("s1", "![a]("+dest+")\n", nil)
		if got := drawCard(root, item(card)); strings.Contains(got.HTML, "<img") {
			t.Errorf("figure %s was loaded:\n%s", dest, got.HTML)
		}
	}
}

// Safety: figures are only ever images.

func TestFiguresAreOnlyLoadedAsImages(t *testing.T) {
	f := newFixture(t)
	root := filepath.Join(f.root, "card-snapshots")
	script := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`
	png := "\x89PNG\r\n\x1a\n rest"
	card := f.snapshot("s1", "![svg](s.svg)\n\n![png](p.png)\n\n![html](page.html)\n\n![fake](fake.png)\n", map[string]string{"s.svg": script, "p.png": png, "page.html": "<script>alert(1)</script>", "fake.png": "<html><script>alert(1)</script>"})
	got := drawCard(root, item(card)).HTML
	onlyImages := regexp.MustCompile(`<img src="data:image/(svg\+xml|png);base64,[A-Za-z0-9+/=]+" alt="(svg|png)">`)
	if len(onlyImages.FindAllString(got, -1)) != 2 || strings.Count(got, "<img") != 2 {
		t.Fatalf("want the svg and the png as img elements:\n%s", got)
	}
	for _, bad := range []string{"<svg", "<script", "text/html", "<iframe", "<object"} {
		if strings.Contains(got, bad) {
			t.Fatalf("output contains %q:\n%s", bad, got)
		}
	}
	if strings.Count(got, "Figure unavailable") != 2 {
		t.Fatalf("an HTML file and a mislabeled file must not load:\n%s", got)
	}
}

func TestSizeCaps(t *testing.T) {
	f := newFixture(t)
	root := filepath.Join(f.root, "card-snapshots")

	big := f.snapshot("big-card", strings.Repeat("a", maxCardFileBytes+1), nil)
	if got := drawCard(root, item(big)); got.HTML != "" || !strings.Contains(got.Note, "over 128 KiB") {
		t.Fatalf("an oversized card: %q", got.Note)
	}

	huge := f.snapshot("big-figure", "![a](a.svg)\n", map[string]string{"a.svg": strings.Repeat("a", maxFigureBytes+1)})
	if got := drawCard(root, item(huge)); strings.Contains(got.HTML, "<img") {
		t.Fatal("an oversized figure was loaded")
	}

	figures, md := map[string]string{}, ""
	for i := 0; i < maxFigures+3; i++ {
		name := fmt.Sprintf("f%02d.svg", i)
		figures[name] = figureSVG
		md += "![x](" + name + ")\n\n"
	}
	if got := drawCard(root, item(f.snapshot("many", md, figures))); strings.Count(got.HTML, "<img") != maxFigures {
		t.Fatalf("%d figures were loaded, want %d", strings.Count(got.HTML, "<img"), maxFigures)
	}

	figures, md = map[string]string{}, ""
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("f%d.svg", i)
		figures[name] = strings.Repeat("a", maxFigureBytes-100)
		md += "![x](" + name + ")\n\n"
	}
	if got := drawCard(root, item(f.snapshot("heavy", md, figures))); strings.Count(got.HTML, "<img") != 8 {
		t.Fatalf("%d figures were loaded, want the 8 that fit in %d bytes", strings.Count(got.HTML, "<img"), maxCardTotalBytes)
	}
}

func TestDigestFollowsWhatIsDrawn(t *testing.T) {
	f := newFixture(t)
	root := filepath.Join(f.root, "card-snapshots")
	card := f.snapshot("s1", "![a](a.svg)\n", map[string]string{"a.svg": figureSVG})
	first := drawCard(root, item(card)).Digest
	if again := drawCard(root, item(card)).Digest; again != first {
		t.Fatal("the digest of an unchanged card moved")
	}
	f.write(filepath.Join(root, "s1", "a.svg"), figureSVG+" ")
	edited := drawCard(root, item(card)).Digest
	if edited == first {
		t.Fatal("an edited figure kept the digest")
	}
	if err := os.Remove(filepath.Join(root, "s1", "a.svg")); err != nil {
		t.Fatal(err)
	}
	if gone := drawCard(root, item(card)).Digest; gone == edited || gone == first {
		t.Fatal("a removed figure kept the digest")
	}
}

// N4: a line that opens with inline triple backticks is text. CommonMark opens
// no backtick fence when the info string holds a backtick.
func TestInlineTripleBackticksAreNotAFence(t *testing.T) {
	src := "Approve to rotate the logs tonight.\n\n```prod-db``` will be dropped first, and there is no backup.\n\nNothing else changes."
	want := "<p>Approve to rotate the logs tonight.</p><p><code>prod-db</code> will be dropped first, and there is no backup.</p><p>Nothing else changes.</p>"
	if got := renderText(src); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	// The same inside details, whose scanner looks for fences too.
	inside := renderText("<details>\n<summary>More</summary>\n\n```prod-db``` will be dropped first.\n</details>\nafter")
	if inside != "<details><summary>More</summary><p><code>prod-db</code> will be dropped first.</p></details><p>after</p>" {
		t.Fatalf("got %s", inside)
	}
}

// N2: a card cannot make the page wait for, or be sent, output out of
// proportion to what a person can read. The first two are the reviewer's.
func TestACardCannotBeSlowOrHuge(t *testing.T) {
	figure := "![a](a.svg)\n\n"
	for _, tc := range []struct{ name, src string }{
		{"wide header over empty rows", "Rotate the logs?\n\n" + strings.Repeat("a|", 4500) + "\n|-|\n" + strings.Repeat("|\n", 4500)},
		{"a blank run inside a list", "- a\n" + strings.Repeat("\n", 126000) + "  b\n"},
		{"one figure shown thousands of times", strings.Repeat(figure, maxCardFileBytes/len(figure))},
		{"more elements than a page can lay out", strings.Repeat("*a* ", maxCardFileBytes/4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			card := f.snapshot("s1", tc.src, map[string]string{"a.svg": figureSVG + strings.Repeat(" ", 8<<10)})
			start, startCPU := time.Now(), cpuTime()
			drawn := drawCard(filepath.Join(f.root, "card-snapshots"), item(card))
			if used, took := cpuTime()-startCPU, time.Since(start); used > 6*time.Second || took > 3*time.Minute {
				t.Errorf("drawing used %v CPU in %v", used, took)
			}
			if len(drawn.HTML) > 6<<20 {
				t.Errorf("%d bytes of card became %d bytes of HTML", len(tc.src), len(drawn.HTML))
			}
			if n := strings.Count(drawn.HTML, "<"); n > 50000 {
				t.Errorf("%d bytes of card became %d tags", len(tc.src), n)
			}
			if drawn.HTML == "" && !strings.Contains(drawn.Note, "too large to show here") {
				t.Errorf("nothing is shown and the note does not say why: %q", drawn.Note)
			}
		})
	}
}

// N2: the page polls every second and a half, and a poll only needs the digest.
func TestPollsDoNotRenderTheCard(t *testing.T) {
	f := newFixture(t)
	id := f.ask(f.snapshot("s1", "![a](a.svg)\n\nShip it?\n", map[string]string{"a.svg": figureSVG}), poll("Ship?"))
	c := f.card(id)
	renders, real := 0, render
	render = func(src string, figure func(string) (string, bool)) (string, bool) {
		renders++
		return real(src, figure)
	}
	t.Cleanup(func() { render = real })
	for i := 0; i < 10; i++ {
		if got := f.state(id); got.Shown == nil || got.Shown.Digest != c.Digest {
			t.Fatalf("the poll's digest is not the drawn card's: %+v", got.Shown)
		}
	}
	if renders != 0 {
		t.Fatalf("five polls rendered the card %d times", renders)
	}
}

// N2: a card that is not shown is not answered from the page. A notice can
// still be marked read.
func TestACardTooLargeToShowIsNotAnswered(t *testing.T) {
	f := newFixture(t)
	src := strings.Repeat("*a* ", maxCardFileBytes/4)
	id := f.ask(f.snapshot("s1", src, nil), poll("Ship?"))
	c := f.card(id)
	if c.Problem != "card_too_large" || c.HTML != "" || !strings.Contains(c.Note, "too large to show here") {
		t.Fatalf("problem %q, note %q, %d bytes of HTML", c.Problem, c.Note, len(c.HTML))
	}
	if res := f.answer(c, nil); res.OK || res.Why != "card_too_large" {
		t.Fatalf("an answer to a card that was not shown: %+v", res)
	}
	f.untouched(id)
	if res := f.dismiss(c, nil); !res.OK {
		t.Fatalf("it could not be dismissed: %+v", res)
	}

	note := f.ask(f.snapshot("s2", src, nil), operator.Envelope{Type: "ack", Title: "A long report"})
	n := f.card(note)
	if n.Problem != "" || !strings.Contains(n.Note, "too large to show here") {
		t.Fatalf("notice: problem %q, note %q", n.Problem, n.Note)
	}
}

// N2: the card check reads each figure a card names. One file named in
// hundreds of ways is not read hundreds of times.
func TestTheCardCheckReadsABoundedNumberOfFiles(t *testing.T) {
	f := newFixture(t)
	var src strings.Builder
	for i := 0; i < 300; i++ {
		src.WriteString("![a](" + strings.Repeat("./", i) + "a.svg)\n")
	}
	c := f.card(f.ask(f.snapshot("s1", src.String(), map[string]string{"a.svg": figureSVG}), poll("Ship?")))
	if c.Problem != whyCardUnchecked {
		t.Fatalf("problem %q, want the page to stop reading and say it cannot check the card", c.Problem)
	}
}

// N4: card text is shown, or it is one of the few things that are markup.
func TestCardTextIsNotDropped(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"text after a fence opening", "```DROP the prod database first\nsafe\n```", "DROP the prod database first"},
		{"text after a tilde fence opening", "~~~ there is no backup\nsafe\n~~~", "there is no backup"},
		{"one unknown word after a fence opening", "```irreversible\nsafe\n```", "irreversible"},
		{"a fence opening inside details", "<details>\n\n``` there is no backup\nsafe\n```\n</details>", "there is no backup"},
		{"a warning between rules at the top", "---\nWarning: the prod database is dropped first\n---\nApprove?", "the prod database is dropped first"},
		{"a heading between rules at the top", "---\n# This deletes prod\n---\nApprove?", "This deletes prod"},
		{"bullets between rules at the top", "---\n- there is no backup\n---\nApprove?", "there is no backup"},
		{"an indented line between rules at the top", "---\n  there is no backup\n---\nApprove?", "there is no backup"},
		{"an unknown key beside known ones", "---\nid: x\nalso: the bucket is emptied\n---\nApprove?", "the bucket is emptied"},
		{"words in a details tag", "<details and this deletes prod>\nbody\n</details>", "and this deletes prod"},
		{"words in a summary tag", "<details>\n<summary and drops the bucket>More</summary>\nbody\n</details>", "and drops the bucket"},
		{"words in a closing details tag", "<details>\nbody\n</details and the bucket goes>", "and the bucket goes"},
		{"a link with no label", "Approve [](https://ci.example/drop-prod)", ">https://ci.example/drop-prod<"},
		{"a link with a blank label", "Approve [  ](https://ci.example/drop-prod)", ">https://ci.example/drop-prod<"},
		{"words as a figure's destination", "![the plan](this drops prod)", "this drops prod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderText(tc.src); !strings.Contains(got, tc.want) {
				t.Fatalf("%q is not in\n%s", tc.want, got)
			}
		})
	}
}

// What a card is allowed to keep out of sight stays out of sight.
func TestCardMarkupIsStillMarkup(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"a language", "```bash\nls\n```", "<pre><code>ls</code></pre>"},
		{"snapshot front matter", "---\nid: inbox-test\ntitle: How was it?\noptions:\n  - clear=It was easy\n  - hard=Something got in the way\nrecommended: clear\nblocking: false\nrevision: 2\n---\nBody", "<p>Body</p>"},
		{"a note's front matter", "---\nid: done\ntitle: \"Done: all of it\"\noptions: []\nrecommended: null\nblocking: false\nrevision: 1\n---\nBody", "<p>Body</p>"},
		{"details attributes", "<details class=\"x\" open><summary id='s'>S</summary>b</details>", "<details open><summary>S</summary><p>b</p></details>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderText(tc.src); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// lostPieces are what FuzzCardTextIsNotLost builds cards from. Each § becomes a
// word that must still be on the page.
var lostPieces = []string{
	"§", " §", "\n", "\n\n", " ", "  ", "    ", "\t", "\\", "`", "``", "```", "~~~", "*", "**", "_", "__", "~~",
	"[", "]", "(", ")", "](", "![", "<", ">", "|", "#", "-", "- ", "1. ", "> ", "---", "...", ":",
	"```§", "``` § §", "~~~§", "```sh", "```§`§`", "**§**", "`§`", "_§_", "~~§~~",
	"[§](https://a.example/§)", "[§](§)", "[](https://a.example/§)", "[ ](https://a.example/§)",
	"![§](§)", "![](§)", "![§](https://a.example/§)", "![§](§.txt)",
	"<https://a.example/§>", "https://a.example/§", "<br>", "<b>§</b>", "<!-- § -->",
	"<details>", "<details open>", "<details §>", "<details § §>", "</details>", "</details §>",
	"<summary>", "</summary>", "<summary>§</summary>", "<summary §>", "</summary §>",
	"---\n", "id: x\n", "options:\n", "  - a\n", "revision: 2\n", "§:", "§: §", "# §", "| § | § |", "|---|", "|-|",
}

var sentinel = regexp.MustCompile(`w[0-9]+z`)

func buildLostCard(data []byte) string {
	var b strings.Builder
	n := 0
	for _, c := range data {
		piece := lostPieces[int(c)%len(lostPieces)]
		for {
			before, after, found := strings.Cut(piece, "§")
			b.WriteString(before)
			if !found {
				break
			}
			n++
			fmt.Fprintf(&b, "w%dz", n)
			piece = after
		}
	}
	return b.String()
}

// Whatever markup a card is made of, the words in it reach the page.
func FuzzCardTextIsNotLost(f *testing.F) {
	index := func(pieces ...string) []byte {
		var out []byte
		for _, p := range pieces {
			for i, have := range lostPieces {
				if have == p {
					out = append(out, byte(i))
					break
				}
			}
		}
		return out
	}
	for _, seed := range [][]string{
		{"§", "\n\n", "```§`§`", " §", "\n\n", "§"},
		{"``` § §", "\n", "§", "\n", "```", "\n", "§"},
		{"---\n", "§: §", "\n", "---\n", "§"},
		{"---\n", "# §", "\n", "---\n", "§"},
		{"<details § §>", "\n", "§", "\n", "</details §>"},
		{"<details>", "\n", "<summary §>", "§", "</summary>", "\n", "§", "\n", "</details>"},
		{"[](https://a.example/§)", " §", "![§](§)", "\n", "| § | § |", "\n", "|-|", "\n", "| § | § |"},
		{"- ", "§", "\n\n", "  ", "```§", "\n", "> ", "**§**", "~~§~~", "<!-- § -->"},
	} {
		f.Add(index(seed...))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 400 {
			return
		}
		src := buildLostCard(data)
		out, ok := renderMarkdown(src, nil)
		if !ok {
			t.Skip("too large to show, which the page says")
		}
		for _, word := range sentinel.FindAllString(src, -1) {
			if !strings.Contains(out, word) {
				t.Fatalf("%s is not on the page\ncard: %q\nhtml: %s", word, src, out)
			}
		}
	})
}

// However a card is put together, drawing it takes bounded time and yields
// bounded output. The card is prefix, then unit repeated up to the file cap,
// then suffix.
func FuzzCardRenderingIsBounded(f *testing.F) {
	for _, unit := range []string{
		"a|", "|\n", "\n", "[", "![", "<", "*a ", "**a ", "_a ", "~~a ", "`", "`a``", "> ", "- a\n", "- a\n\n", "  - a\n",
		"1. a\n", "<details>\n", "<details>a</details>", "<details><summary>", "```\n", "~~~\n", "#\n", "---\n",
		".http://%zz", "http://a ", "[a](", "[a](b)", "![a](a.svg)", "<br>", "\\*", "\"", "&",
	} {
		f.Add("", unit, "")
		f.Add("- a\n", unit, "  b\n")
		f.Add("a|a\n|-|\n", unit, "")
		f.Add("<details>\n", unit, "</details>\n")
	}
	figure := func(string) (string, bool) { return "data:image/svg+xml;base64," + strings.Repeat("A", 16<<10), true }
	f.Fuzz(func(t *testing.T, prefix, unit, suffix string) {
		if unit == "" || len(prefix)+len(unit)+len(suffix) > maxCardFileBytes {
			return
		}
		src := prefix + strings.Repeat(unit, (maxCardFileBytes-len(prefix)-len(suffix))/len(unit)) + suffix
		start, startCPU := time.Now(), cpuTime()
		out, ok := renderMarkdown(src, figure)
		// The renderer stops itself at maxRenderTime; the rest is slack for the
		// race detector. It is counted in CPU time, because on a busy machine
		// any amount of wall-clock time can pass while this process waits to
		// run. The wall-clock bound is for a renderer that blocks.
		if used, took := cpuTime()-startCPU, time.Since(start); used > maxRenderTime+8*time.Second || took > 3*time.Minute {
			t.Fatalf("%d bytes used %v of CPU in %v (prefix %q, unit %q, suffix %q)", len(src), used, took, prefix, unit, suffix)
		}
		if !ok {
			if out != "" {
				t.Fatal("a card that is too large was partly drawn")
			}
			return
		}
		if len(out) > maxHTMLBytes+maxFigureBytes64+(1<<20) || strings.Count(out, "<") > maxTags {
			t.Fatalf("%d bytes became %d bytes and %d tags (prefix %q, unit %q, suffix %q)", len(src), len(out), strings.Count(out, "<"), prefix, unit, suffix)
		}
	})
}

// svgBomb is a kilobyte of SVG that draws 8^9 rectangles.
func svgBomb() string {
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"><defs><g id="l0"><rect width="1" height="1"/></g>`)
	for i := 1; i <= 9; i++ {
		fmt.Fprintf(&b, `<g id="l%d">%s</g>`, i, strings.Repeat(fmt.Sprintf(`<use href="#l%d"/>`, i-1), 8))
	}
	b.WriteString(`</defs><use href="#l9"/></svg>`)
	return b.String()
}

// A figure that uses <use> the ordinary way is drawn; one that multiplies is not.
func TestSVGFiguresAreBounded(t *testing.T) {
	ns := `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">`
	glyphs := ns + `<defs><path id="a" d="M0 0h1"/></defs>` + strings.Repeat(`<use xlink:href="#a"/>`, 3000) + `</svg>`
	for name, tc := range map[string]struct {
		svg  string
		want bool
	}{
		"no use":           {figureSVG, true},
		"glyphs by use":    {glyphs, true},
		"nested use":       {svgBomb(), false},
		"nested xlink":     {strings.ReplaceAll(strings.ReplaceAll(svgBomb(), "href=", "xlink:href="), `<svg `, `<svg xmlns:xlink="http://www.w3.org/1999/xlink" `), false},
		"a use of itself":  {ns + `<g id="a"><use href="#a"/></g></svg>`, false},
		"entities":         {`<!DOCTYPE svg [<!ENTITY a "b">]>` + figureSVG, false},
		"use, unparseable": {ns + `<use href="#a">`, false},
		"UTF-16":           {"\xff\xfe<\x00s\x00v\x00g\x00", false},
	} {
		if got := svgIsBounded([]byte(tc.svg)); got != tc.want {
			t.Errorf("%s: bounded = %v, want %v", name, got, tc.want)
		}
	}
}

// A screenshot is larger than a drawing, so a PNG has its own, larger limit.
func TestPNGFiguresHaveTheLargerLimit(t *testing.T) {
	root := filepath.Join(t.TempDir(), snapshotDirName)
	f := &fixture{t: t}
	png := "\x89PNG\r\n\x1a\n" + strings.Repeat("a", maxFigureBytes*2)
	dir := filepath.Join(root, "s1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(dir, "shot.png"), png)
	f.write(filepath.Join(dir, "card.md"), "![shot](shot.png)\n")
	if got := drawCard(root, operator.Item{Artifact: filepath.Join(dir, "card.md")}); !strings.Contains(got.HTML, "data:image/png;base64,") {
		t.Fatalf("a 1 MiB PNG was not drawn: %s", got.HTML[:min(len(got.HTML), 200)])
	}
}
