package docs

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const rcbDocs = "https://github.com/NotDesigned/remote-claude-browser/blob/main/"

func (d *doc) headings() map[string]bool {
	h := map[string]bool{}
	for i, l := range d.lines {
		if m := headRe.FindStringSubmatch(l); m != nil && !d.code[i] {
			h[strings.ReplaceAll(m[2], "`", "")] = true
		}
	}
	return h
}

// section is the lines under the "## name" heading, up to the next "## ".
func (d *doc) section(name string) []string {
	start := slices.Index(d.lines, "## "+name)
	if start < 0 {
		return nil
	}
	end := slices.IndexFunc(d.lines[start+1:], func(l string) bool { return strings.HasPrefix(l, "## ") })
	if end < 0 {
		return d.lines[start+1:]
	}
	return d.lines[start+1 : start+1+end]
}

// TestChangelog: 「未发布」 first, then the versions from new to old, each
// with a date and the four parts, 「无」 in an empty one. release.sh and the
// release notes depend on this.
func TestChangelog(t *testing.T) {
	d := load(t, changelog)
	for _, e := range checkChangelog(d.lines) {
		t.Errorf("%s: %s", d.path, e)
	}
}

func checkChangelog(lines []string) (errs []string) {
	version := regexp.MustCompile(`^## (\d+)\.(\d+)\.(\d+)（(\d{4}-\d\d-\d\d)）$`)
	parts := []string{"新增", "变更", "移除", "升级步骤"}
	var last []int
	lastDate := "9999"
	where := ""
	part, text := len(parts), true // the current part, and whether it has text
	endPart := func() {
		if !text {
			errs = append(errs, fmt.Sprintf("%s: 「%s」 is empty; write 「无」", where, parts[part]))
		}
	}
	endVersion := func() {
		endPart()
		if part < len(parts)-1 {
			errs = append(errs, fmt.Sprintf("%s: no 「%s」", where, parts[part+1]))
		}
	}
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "## "):
			endVersion()
			first := where == ""
			where, part, text = l, -1, true
			if first {
				if l != "## 未发布" {
					errs = append(errs, l+": the first version must be 未发布")
				}
				continue
			}
			if strings.HasSuffix(l, " 及更早") {
				return errs // the older ones are in docs/records
			}
			m := version.FindStringSubmatch(l)
			if m == nil {
				errs = append(errs, l+": want ## X.Y.Z（YYYY-MM-DD）")
				continue
			}
			var v []int
			for _, s := range m[1:4] {
				n, _ := strconv.Atoi(s)
				v = append(v, n)
			}
			if _, err := time.Parse(time.DateOnly, m[4]); err != nil || last != nil && slices.Compare(v, last) >= 0 || m[4] > lastDate {
				errs = append(errs, l+": not older than the version above it")
			}
			last, lastDate = v, m[4]
		case strings.HasPrefix(l, "### "):
			endPart()
			if part++; part >= len(parts) || l != "### "+parts[part] {
				errs = append(errs, fmt.Sprintf("%s: unexpected %s; want %s in this order", where, l, strings.Join(parts, ", ")))
				part = len(parts) // one message a version
				continue
			}
			text = false
		case strings.TrimSpace(l) != "":
			text = true
		}
	}
	endVersion()
	return errs
}

func TestCheckChangelog(t *testing.T) {
	version := func(h string, parts ...string) string {
		s := h + "\n\n"
		for _, p := range parts {
			s += "### " + p + "\n\n无\n\n"
		}
		return s
	}
	all := []string{"新增", "变更", "移除", "升级步骤"}
	next := version("## 未发布", all...)
	for text, want := range map[string]string{
		next + version("## 1.10.0（2026-02-01）", all...) + version("## 1.9.0（2026-02-01）", all...): "",
		version("## 1.0.0（2026-02-01）", all...):                                                   "first version",
		next + version("## 1.0.0", all...):                                                        "want ## X.Y.Z",
		next + version("## 1.0.0（2026-02-31）", all...):                                            "not older",
		next + version("## 1.0.0（2026-02-01）", all...) + version("## 1.0.0（2026-01-01）", all...):  "not older",
		next + version("## 1.1.0（2026-02-01）", all...) + version("## 1.0.0（2026-03-01）", all...):  "not older",
		next + version("## 1.0.0（2026-02-01）", all[:3]...):                                        "no 「升级步骤」",
		next + version("## 1.0.0（2026-02-01）", "变更", "新增", "移除", "升级步骤"):                          "unexpected",
		next + "## 1.0.0（2026-02-01）\n### 新增\n### 变更\n无\n### 移除\n无\n### 升级步骤\n无\n":                "「新增」 is empty",
	} {
		got := strings.Join(checkChangelog(strings.Split(text, "\n")), "\n")
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("want %q, got %q for\n%s", want, got, text)
		}
	}
}

// TestRecordsAreFrozen: what is in docs/records since the last release stays
// as it was written.
func TestRecordsAreFrozen(t *testing.T) {
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	tag, err := git("describe", "--tags", "--abbrev=0")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("needs the repository's tags (fetch-depth: 0)")
		}
		t.Skip("needs git and a release tag")
	}
	if out, err := git("diff", "--name-only", "--diff-filter=a", tag, "--", records); err != nil || out != "" {
		t.Errorf("records changed since %s: %s %v", tag, out, err)
	}
	name := regexp.MustCompile(`^` + records + `\d{4}-\d\d-\d\d-.+\.md$`)
	for _, d := range docs(t) {
		if strings.HasPrefix(d.path, records) && !name.MatchString(d.path) {
			t.Errorf("%s: want %sYYYY-MM-DD-主题.md", d.path, records)
		}
	}
}

// living are the documents that describe the current version.
func living(t *testing.T) []*doc {
	return slices.DeleteFunc(docs(t), func(d *doc) bool {
		return d.path == rulesFile || d.path == changelog || strings.HasPrefix(d.path, records)
	})
}

// TestNames: files, directories, constants and sections that the documents
// name exist.
func TestNames(t *testing.T) {
	var (
		pathRe    = regexp.MustCompile("`((?:cmd|internal|deploy|docs|scripts|test|\\.github)/[A-Za-z0-9_./-]+)`(?: 的 `(\\w+)`)?")
		pkgRe     = regexp.MustCompile("`([a-z]+)\\.([A-Z]\\w+)`")
		sectionRe = regexp.MustCompile(`(?:上文|下文)(?:的)?((?:「[^」]+」(?:里|中)?(?:、|和)?)+)`)
		quoteRe   = regexp.MustCompile(`「([^」]+)」`)
	)
	// has reports whether word is in the file or directory p.
	has := func(p, word string) bool {
		found := false
		re := regexp.MustCompile(`\b` + word + `\b`)
		filepath.WalkDir(p, func(f string, e os.DirEntry, err error) error {
			if err == nil && !e.IsDir() && !strings.HasSuffix(f, "_test.go") {
				b, _ := os.ReadFile(f)
				found = found || re.Match(b)
			}
			return nil
		})
		return found
	}
	for _, d := range living(t) {
		headings := d.headings()
		for i, l := range d.lines {
			if d.code[i] {
				continue
			}
			for _, m := range pathRe.FindAllStringSubmatch(l, -1) {
				p := filepath.Join(root, filepath.FromSlash(m[1]))
				if _, err := os.Stat(p); err != nil {
					t.Errorf("%s:%d: %s does not exist", d.path, i+1, m[1])
				} else if m[2] != "" && !has(p, m[2]) {
					t.Errorf("%s:%d: %s has no %s", d.path, i+1, m[1], m[2])
				}
			}
			for _, m := range pkgRe.FindAllStringSubmatch(l, -1) {
				p := filepath.Join(root, "internal", m[1])
				if _, err := os.Stat(p); err == nil && !has(p, m[2]) {
					t.Errorf("%s:%d: internal/%s has no %s", d.path, i+1, m[1], m[2])
				}
			}
			for _, m := range sectionRe.FindAllStringSubmatch(l, -1) {
				for _, q := range quoteRe.FindAllStringSubmatch(m[1], -1) {
					if !headings[q[1]] {
						t.Errorf("%s:%d: no section 「%s」 in this file", d.path, i+1, q[1])
					}
				}
			}
		}
	}
}

// TestOneReader: users' and deployers' documents hold only what those readers
// do.
func TestOneReader(t *testing.T) {
	for _, d := range living(t) {
		for i, l := range d.lines {
			if d.path == "docs/usage.md" && regexp.MustCompile(`\bdocker\b|compose|\.env\b`).MatchString(l) {
				t.Errorf("%s:%d: Docker, compose files and .env are the deployer's: %s", d.path, i+1, l)
			}
			if d.path != "README.md" && strings.Contains(l, "](") && strings.Contains(l, "records/") {
				t.Errorf("%s:%d: only README's table links to records", d.path, i+1)
			}
			for _, h := range regexp.MustCompile(`[\w.-]*example\.(?:com|org|net)`).FindAllString(l, -1) {
				if h != "browser.example.com" {
					t.Errorf("%s:%d: the example host is browser.example.com, not %s", d.path, i+1, h)
				}
			}
		}
	}
}

// TestDecisions: a decision takes at most 3 sentences.
func TestDecisions(t *testing.T) {
	lines := load(t, "docs/architecture.md").section("决策")
	if len(lines) == 0 {
		t.Fatal("docs/architecture.md has no 「决策」")
	}
	for _, l := range lines {
		if n := strings.Count(l, "。"); n > 3 {
			t.Errorf("%d sentences, at most 3: %s", n, l)
		}
	}
}

// TestQuickStart: the commands of README's 「上手」 are ones the end-to-end
// test runs. account login needs a real account: CI only checks its link
// (TestRealSignInLink).
func TestQuickStart(t *testing.T) {
	e2e, err := os.ReadFile(filepath.Join(root, "test/integration.sh"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range load(t, "README.md").section("上手") {
		m := regexp.MustCompile(`(?:^|&& )remote-cc ((?:[a-z]+ )*)`).FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n++
		if cmd := strings.TrimSpace(m[1]); cmd != "" && cmd != "account login" && !strings.Contains(string(e2e), "remote-cc "+cmd+" ") {
			t.Errorf("README's 「上手」 uses %q, which test/integration.sh does not run", cmd)
		}
	}
	if n < 5 {
		t.Errorf("only %d commands found under 「上手」", n)
	}
}

// TestRCBLinks: links to the other repository use the anchors both agreed on
// (docs/documentation.md, 「对外锚点」), and both use the same terms. With RCC_TEST_RCB_LINKS=1 (release.sh)
// they must exist there, too.
func TestRCBLinks(t *testing.T) {
	linkRe := regexp.MustCompile(regexp.QuoteMeta(rcbDocs) + `[^)>\s]+`)
	agreed := map[string]bool{}
	for _, l := range load(t, rulesFile).section("对外锚点") {
		for _, u := range linkRe.FindAllString(l, -1) {
			agreed[u] = true
		}
	}
	if len(agreed) == 0 {
		t.Fatalf("%s 「对外锚点」 lists no links to RCB", rulesFile)
	}
	for _, d := range living(t) {
		for i, l := range d.lines {
			for _, u := range linkRe.FindAllString(l, -1) {
				if !agreed[u] {
					t.Errorf("%s:%d: %s is not in %s 「对外锚点」", d.path, i+1, u, rulesFile)
				}
			}
		}
	}
	if os.Getenv("RCC_TEST_RCB_LINKS") == "" {
		return
	}
	theirs, err := fetch("https://raw.githubusercontent.com/NotDesigned/remote-claude-browser/main/" + rulesFile)
	if err != nil {
		t.Fatal(err)
	}
	ours := load(t, rulesFile).section("术语")
	for i, l := range parse(rulesFile, theirs).section("术语") {
		if i >= len(ours) || ours[i] != l {
			t.Errorf("%s 「术语」 differs from RCB's, which has: %s", rulesFile, l)
		}
	}
	pages := map[string]map[string]bool{}
	for u := range agreed {
		page, anchor, _ := strings.Cut(strings.TrimPrefix(u, rcbDocs), "#")
		if pages[page] == nil {
			text, err := fetch("https://raw.githubusercontent.com/NotDesigned/remote-claude-browser/main/" + page)
			if err != nil {
				t.Fatal(err)
			}
			pages[page] = anchors(parse(page, text))
		}
		if !pages[page][anchor] {
			t.Errorf("RCB has no %s#%s", page, anchor)
		}
	}
}

func fetch(url string) (string, error) {
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%s: %s", url, resp.Status)
	}
	return string(b), err
}
