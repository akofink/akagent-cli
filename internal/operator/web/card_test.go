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

func render(src string) string {
	return renderMarkdown(src, func(dest string) (string, bool) {
		if dest == "ok.svg" {
			return "data:image/svg+xml;base64,AAAA", true
		}
		return "", false
	})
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
		{"remote image is not loaded", "![pixel](https://evil.example/p.png)", `<span class="missing">Figure unavailable: pixel</span>`},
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
		{"unclosed details", "<details><summary>a</summary>\nrest", "<details><summary>a</summary><p>rest</p></details>"},
		{"a closing tag inside code", "<details><summary>a</summary>\n```\n</details>\n```\nstill inside\n</details>", "<details><summary>a</summary><pre><code>&lt;/details&gt;</code></pre><p>still inside</p></details>"},
		{"details without a summary", "<details>\nbody\n</details>", "<details><summary>Details</summary><p>body</p></details>"},
		{"other raw HTML is text", `<b onmouseover="alert(1)">hi</b>`, "<p>&lt;b onmouseover=&#34;alert(1)&#34;&gt;hi&lt;/b&gt;</p>"},
		{"html comments are shown", "<!-- also delete the bucket -->", "<p>&lt;!-- also delete the bucket --&gt;</p>"},
		{"invisible characters are marked", "pay \u202eno one\x1b[2J", "<p>pay ?no one?[2J</p>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := render(tc.in); got != tc.want {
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
		onlyAllowedTags(t, src, render(src))
	}
}

func FuzzCardTextNeverBecomesMarkup(f *testing.F) {
	for _, src := range hostileCards {
		f.Add(src)
	}
	f.Fuzz(func(t *testing.T, src string) { onlyAllowedTags(t, src, render(src)) })
}

func TestRenderingIsBounded(t *testing.T) {
	for _, src := range []string{
		strings.Repeat(">", maxCardFileBytes),
		strings.Repeat("<details>\n", maxCardFileBytes/10),
		strings.Repeat("[", maxCardFileBytes),
		strings.Repeat("**a ", maxCardFileBytes/4),
		strings.Repeat("- a\n  ", maxCardFileBytes/6),
	} {
		start := time.Now()
		render(src)
		if took := time.Since(start); took > 20*time.Second {
			t.Fatalf("rendering %.20q… took %v", src, took)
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
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("f%d.svg", i)
		figures[name] = strings.Repeat("a", maxFigureBytes-100)
		md += "![x](" + name + ")\n\n"
	}
	if got := drawCard(root, item(f.snapshot("heavy", md, figures))); strings.Count(got.HTML, "<img") != 4 {
		t.Fatalf("%d figures were loaded, want the 4 that fit in %d bytes", strings.Count(got.HTML, "<img"), maxCardTotalBytes)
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
