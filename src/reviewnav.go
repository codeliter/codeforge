package src

import (
	"cmp"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/codeliter/codeforge/src/forms"
	"github.com/codeliter/codeforge/src/review"
)

// What the review view offers besides the review's own text, so the reader can check a finding without leaving it:
// each finding's place as a link and a file to open, more of the code around it, everything the change did to its
// file, where the code it is about is used, the files in the order that matters, a map of how the places connect,
// and an outline beside it all on a wide terminal.

const (
	// A terminal at least outlineMin columns wide gets the outline: a share of the width within bounds, and a gap.
	outlineMin   = 150
	outlineShare = 4
	outlineLeast = 34
	outlineMost  = 46
	outlineGap   = 3
	// moreContext is how many more lines "more code" shows above and below a finding.
	moreContext = 25
	// usesShown bounds the uses listed under a finding, and usesLimit all the searches for them together: the view
	// never waits longer than that to open, and findings past it show no uses.
	usesShown = 10
	usesLimit = 4 * time.Second
	// The keys a finding shows more on.
	keyMoreCode    = "+"
	keyWholeChange = "d"
	keyUses        = "R"
	// explainQuestion is what forms.KeyExplain asks the reviewer about a finding.
	explainQuestion = "Explain this finding: what goes wrong and when, what in the code shows it, and how sure you are. " +
		"Keep the finding as it is unless explaining it changes your mind."
	orderNote = "Files are in the order of what they ask of the author: blocking findings first, tests after the code."
)

// outlineWidth is the room the outline and its gap take beside the review, 0 when the terminal is too narrow for
// both or the forms helper is too old to draw one.
func outlineWidth(st codeStyle) int {
	if !st.wrap || st.width < outlineMin || forms.InstalledProtocol() < forms.OutlineProtocol {
		return 0
	}
	return min(outlineMost, max(outlineLeast, st.width/outlineShare)) + outlineGap
}

// reviewViewState is what the review view keeps from one opening to the next, while the user sends changes or reads
// the walkthrough in between: the finding the cursor was on and the findings marked as read. A finding is known by
// its place and text, not by its number, which changes when another finding is deleted.
type reviewViewState struct {
	focus, focusKey string
	viewed          map[string]bool
}

// noteKeys names each finding of text by its place and its first line.
func noteKeys(text string) map[string]string {
	keys := map[string]string{}
	for _, s := range findingSpans(reviewLines(text)) {
		keys[s.ID] = s.Place() + "\x00" + s.Raw
	}
	return keys
}

// apply opens a where the user left the view of text.
func (s *reviewViewState) apply(a *forms.Accordion, text string) {
	if s == nil {
		return
	}
	keys := noteKeys(text)
	focus := ""
	for _, sec := range a.Items {
		for _, n := range sec.Notes {
			k := cmp.Or(keys[n.ID], n.ID)
			if s.viewed[k] {
				a.Viewed = append(a.Viewed, n.ID)
			}
			if k == s.focusKey || focus == "" && n.ID == s.focus {
				focus = n.ID
			}
		}
	}
	a.Focus = focus
}

// keep records what the view of text answered. A view that answered nothing, as one that could not open, changes
// nothing.
func (s *reviewViewState) keep(shown forms.Shown, text string) {
	if s == nil || shown.Key == "" && shown.Focus == "" && len(shown.Viewed) == 0 {
		return
	}
	keys := noteKeys(text)
	s.focus, s.focusKey = shown.Focus, cmp.Or(keys[shown.Focus], shown.Focus)
	s.viewed = map[string]bool{}
	for _, id := range shown.Viewed {
		s.viewed[cmp.Or(keys[id], id)] = true
	}
}

// blockingLabel reports whether a finding's label asks for a change before the PR can merge.
func blockingLabel(label string) bool {
	l := strings.ToLower(label)
	return !strings.Contains(l, "non-blocking") && (strings.Contains(l, "blocking") || strings.HasPrefix(l, "issue"))
}

// What a finding asks of the author, most first: labelRank orders findings, and so their files, by it.
const (
	rankBlocks = iota
	rankAsks
	rankInforms
)

func labelRank(label string) int {
	l := strings.ToLower(label)
	switch {
	case blockingLabel(label):
		return rankBlocks
	case strings.HasPrefix(l, "issue"), strings.HasPrefix(l, "suggestion"), strings.HasPrefix(l, "todo"), strings.HasPrefix(l, "question"):
		return rankAsks
	}
	return rankInforms
}

// testFile reports whether a path names a test by the common conventions.
func testFile(p string) bool {
	base := strings.ToLower(path.Base(filepath.ToSlash(p)))
	return strings.Contains(base, "_test.") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") ||
		strings.HasPrefix(base, "test_") || strings.Contains("/"+filepath.ToSlash(p), "/tests/") || strings.Contains("/"+filepath.ToSlash(p), "/__tests__/")
}

var repoName = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)

// placeLink is where a file of the review can be opened from the terminal: the file itself in a checkout, or its
// page on GitHub at the PR's head commit, at line when one is given. It is "" when neither is known.
func placeLink(root string, src review.Source, file string, line int) string {
	switch {
	case root != "":
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(root, file))}
		return u.String()
	case repoName.MatchString(src.Repo) && src.SHA != "":
		link := "https://github.com/" + src.Repo + "/blob/" + url.PathEscape(src.SHA) + "/" + escapePath(file)
		if line > 0 {
			link += "#L" + strconv.Itoa(line)
		}
		return link
	}
	return ""
}

// enrichReview adds to the review's accordion what the view lets the reader do with each finding, and puts the
// files in the order of what they ask of the author. a is the view of text as reviewView built it for st; r reads
// the code (nil when it cannot be read: the findings then keep only what needs no code).
func enrichReview(ctx context.Context, a *forms.Accordion, text string, st codeStyle, r *codeReader, marks map[string]noteMark) {
	lines := reviewLines(text)
	spans := map[string]findingSpan{}
	for _, s := range findingSpans(lines) {
		spans[s.ID] = s
	}
	a.Explain = explainQuestion
	body := st
	if body.wrap {
		body.width = max(minCodeWidth, body.width-len(accordionIndent))
	}
	d := review.DisplayOf(ctx)
	src := d.Source()
	var code codeSource
	uses := &usesFinder{r: r, d: d, src: src, st: body, found: map[string][]codeUse{}, until: time.Now().Add(usesLimit)}
	if r != nil {
		a.Root = r.root
		code = r.source(ctx, body)
	}
	var files []int // the sections that are files of the review
	for i := range a.Items {
		sec := &a.Items[i]
		for j := range sec.Notes {
			n := &sec.Notes[j]
			s, ok := spans[n.ID]
			if !ok {
				continue
			}
			if !slices.Contains(files, i) {
				files = append(files, i)
			}
			file := diffPath("", s.F.Path)
			if r != nil {
				file = r.path(s.F.Path)
			}
			n.Blocking, n.Line = blockingLabel(s.F.Label), s.F.Line
			if validRepoPath(file) {
				if a.Root != "" {
					n.Path = file
				}
				n.Link = placeLink(a.Root, src, file, s.F.Line)
				sec.Link = cmp.Or(sec.Link, placeLink(a.Root, src, file, 0))
			}
			if code == nil {
				continue
			}
			finding := strings.Join(lines[s.Start:s.End], "\n")
			shown := func(change func(*focus)) string {
				out := strings.Trim(renderReview(finding, body, func(f string, fc focus) string {
					change(&fc)
					return code(f, fc)
				}), "\n")
				if m, ok := marks[s.ID]; ok {
					out += m.render(body)
				}
				return out
			}
			add := func(key, label, text string, swap bool) {
				if strings.TrimSpace(text) != "" && text != n.Body {
					n.More = append(n.More, forms.More{Key: key, Label: label, Body: text, Swap: swap})
				}
			}
			add(keyMoreCode, "more code", shown(func(fc *focus) { fc.Extra = moreContext }), true)
			if len(d.Added(file))+len(d.Removed(file)) > 0 {
				add(keyWholeChange, "the file's changes", shown(func(fc *focus) { fc.Whole = true }), true)
			}
			add(keyUses, "uses", uses.text(ctx, s, file), false)
		}
	}
	if len(files) == 0 {
		return
	}
	// What blocks comes first, whatever order the review wrote its files in: a reader's attention is spent from the
	// top. Only the files change places; any other section among them stays where it is.
	rank := func(sec forms.Section) int {
		best, test := rankInforms, 0
		for _, n := range sec.Notes {
			if s, ok := spans[n.ID]; ok {
				best = min(best, labelRank(s.F.Label))
				if testFile(s.F.Path) {
					test = 1
				}
			}
		}
		return best<<1 | test // a test file comes after the code of its rank
	}
	sorted := make([]forms.Section, len(files))
	for k, i := range files {
		sorted[k] = a.Items[i]
	}
	slices.SortStableFunc(sorted, func(x, y forms.Section) int { return rank(x) - rank(y) })
	moved := false
	for k, i := range files {
		moved = moved || a.Items[i].Title != sorted[k].Title
		a.Items[i] = sorted[k]
	}
	if moved {
		a.Intro = strings.TrimSpace(a.Intro + "\n" + st.paint(st.pal.dim, orderNote))
	}
	if r == nil {
		return
	}
	// The map, above the files: which of the places with findings use which.
	var stops []walkStop
	var ids []string // the note of each stop
	for _, i := range files {
		for _, n := range a.Items[i].Notes {
			if s, ok := spans[n.ID]; ok {
				stops = append(stops, walkStop{Path: s.F.Path, Line: s.F.Line, End: s.F.End})
				ids = append(ids, n.ID)
			}
		}
	}
	nodes, fromGenome := reviewMapNodes(ctx, stops, r)
	summary := "which code with findings uses which, by name; numbered as the findings below"
	if fromGenome {
		summary = "which code with findings calls which, from the Genome's call graph; numbered as the findings below"
	}
	tree, places := reviewMapGraph(stops, nodes, fromGenome, body)
	if tree == "" {
		return
	}
	var targets []forms.Target
	for _, p := range places {
		targets = append(targets, forms.Target{Line: p.Line, From: p.From, To: p.To, Note: ids[p.Stop]})
	}
	if len(targets) > 0 {
		summary += "; click one to go to its finding"
	}
	a.Items = slices.Insert(a.Items, files[0], forms.Section{
		Title:   st.paint(st.pal.bold, "Map"),
		Summary: summary,
		Body:    tree,
		Targets: targets,
	})
}

// codeUse is one place a name is written.
type codeUse struct {
	path string
	line int
	text string
}

// usesFinder finds, for a finding, where the code it is about is used.
type usesFinder struct {
	r     *codeReader
	d     *review.Display
	src   review.Source
	st    codeStyle
	found map[string][]codeUse
	until time.Time
}

// grep lists the places the repository writes name as a whole word: in the working tree for local work, at the
// PR's fetched head otherwise. ok is false when the repository cannot be searched.
func (u *usesFinder) grep(ctx context.Context, name string) (uses []codeUse, ok bool) {
	if u.r == nil || u.r.root == "" && u.r.ref == "" {
		return nil, false
	}
	if got, done := u.found[name]; done {
		return got, true
	}
	if !time.Now().Before(u.until) {
		return nil, false
	}
	var args []string
	if u.r.root != "" {
		args = append(args, "-C", u.r.root)
	}
	// -z ends the path with a NUL, so a path with a colon in it is still read whole.
	args = append(args, "grep", "-n", "-z", "-I", "-w", "-F", "-e", name)
	if u.r.ref != "" {
		args = append(args, u.r.ref)
	}
	ctx, cancel := context.WithDeadline(ctx, u.until)
	defer cancel()
	// git grep exits 1 with no match: that is an answer, and so is whatever it printed before a failure.
	out, _ := codeRunner.Run(ctx, "git", append(args, "--")...) //nolint:errcheck // see above
	if ctx.Err() != nil {
		return nil, false // cut short: part of a list would read as all of it
	}
	for _, l := range strings.Split(string(out), "\n") {
		if u.r.ref != "" {
			l = strings.TrimPrefix(l, u.r.ref+":")
		}
		const fields = 3 // path, line, text
		parts := strings.SplitN(l, "\x00", fields)
		if len(parts) != fields {
			continue
		}
		n, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		uses = append(uses, codeUse{path: parts[0], line: n, text: strings.TrimSpace(parts[2])})
	}
	u.found[name] = uses
	return uses, true
}

var (
	goSymbol     = regexp.MustCompile(`^([A-Za-z_]\w*)\.([A-Z]\w*)`)
	majorVersion = regexp.MustCompile(`^v\d+$`)
	issueRef     = regexp.MustCompile(`(?:^|[\s(])#(\d+)\b`)
)

// goDocs lists the documentation of the packages' symbols a finding names in backticks, for a Go file: `strings.Cut`
// in a file that imports strings leads to its page on pkg.go.dev.
func goDocs(file, content string, hints []string) []string {
	if !strings.HasSuffix(file, ".go") {
		return nil
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), "", content, parser.ImportsOnly)
	if err != nil {
		return nil
	}
	imports := map[string]string{}
	for _, imp := range parsed.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(p)
		if majorVersion.MatchString(name) {
			name = path.Base(path.Dir(p))
		}
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = p
	}
	var out []string
	for _, h := range hints {
		if m := goSymbol.FindStringSubmatch(h); m != nil && imports[m[1]] != "" {
			if link := "https://pkg.go.dev/" + imports[m[1]] + "#" + m[2]; !slices.Contains(out, link) {
				out = append(out, link)
			}
		}
	}
	return out
}

// text is what a finding shows under "uses": whether the change wrote its line, where the declaration it sits in
// is named in the repository, and the documentation of what it names. It is "" when none of that is known.
func (u *usesFinder) text(ctx context.Context, s findingSpan, file string) string {
	if u.r == nil {
		return ""
	}
	content, ok := u.r.read(s.F.Path)
	if !ok {
		return ""
	}
	st := u.st
	all := snippetLines(content)
	var out []string
	say := func(l string) { out = append(out, findingIndent+l) }
	if added := u.d.Added(file); added != nil || u.d.Removed(file) != nil {
		if added[s.F.Line] {
			say(st.paint(st.pal.dim, fmt.Sprintf("Line %d is new in the change under review.", s.F.Line)))
		} else {
			say(st.paint(st.pal.dim, fmt.Sprintf("The change under review did not write line %d; it was there before.", s.F.Line)))
		}
	}
	if start, name := stopDeclaration(file, all, s.F.Line); len(name) >= minMapName {
		if uses, ok := u.grep(ctx, name); ok {
			uses = slices.DeleteFunc(slices.Clone(uses), func(c codeUse) bool { return c.path == file && c.line == start })
			if len(uses) == 0 {
				say(st.paint(st.pal.bold, name) + st.paint(st.pal.dim, fmt.Sprintf(", declared at %s:%d, is named nowhere else in the repository.", file, start)))
			} else {
				say(st.paint(st.pal.bold, name) + st.paint(st.pal.dim, fmt.Sprintf(", declared at %s:%d, is named in %s:", file, start, plural(len(uses), "other place"))))
			}
			for i, c := range uses {
				if i == usesShown {
					say(st.paint(st.pal.dim, fmt.Sprintf("  and %d more", len(uses)-usesShown)))
					break
				}
				sign := "  "
				if u.d.Added(c.path)[c.line] {
					sign = st.paint(st.pal.added, "+") + " "
				}
				place := fmt.Sprintf("%s:%d", c.path, c.line)
				room := max(minCodeWidth, st.width-len(findingIndent)-len(sign)-len(place)-len("  "))
				say(sign + st.paint(st.pal.accent, place) + "  " + cutColumns(c.text, room))
			}
		}
	}
	var links []string
	links = append(links, goDocs(file, content, findingFocus(s.F, nil).Hints)...)
	if repoName.MatchString(u.src.Repo) {
		for _, m := range issueRef.FindAllStringSubmatch(s.F.Text, -1) {
			links = append(links, "https://github.com/"+u.src.Repo+"/issues/"+m[1])
		}
	}
	for _, l := range links {
		say(st.paint(st.pal.dim, "Docs: ") + st.paint(st.pal.accent, l))
	}
	return strings.Join(out, "\n")
}
