// Package forms describes the questions codeforge asks at the terminal and has them asked by codeforge-forms, a
// separate program that holds the terminal UI library. Keeping that library out of codeforge itself spares every run,
// hooks included, the library's start-up query of the terminal, which costs five seconds wherever the terminal does
// not answer it.
package forms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// Kind is what a field asks for.
type Kind string

// The field kinds.
const (
	// Select picks one of Options; the answer is its Value.
	Select Kind = "select"
	// MultiSelect picks any number of Options; the answer is their Values.
	MultiSelect Kind = "multiselect"
	// Confirm is a yes or no; the answer is Yes.
	Confirm Kind = "confirm"
	// Input is one line of text; the answer is its Value.
	Input Kind = "input"
	// Text is several lines of text; the answer is its Value.
	Text Kind = "text"
	// Search picks one of Options from a list under a search box that is always shown: typing narrows the list to
	// the options whose label has every word typed. The answer is the Value picked. It takes a page of its own.
	Search Kind = "search"
)

// Option is one choice of a Select or MultiSelect.
type Option struct {
	Label string `json:"label"`
	Value string `json:"value"`
	// Group heads the options of a Search that share it: the list then shows each group as a heading that opens and
	// closes, with its options under it.
	Group string `json:"group,omitempty"`
	// Detail is a second column beside a grouped Search's label, such as a model's context size.
	Detail string `json:"detail,omitempty"`
	// Preview is shown while the option of a grouped Search is under the cursor: in a pane beside the list, the Detail
	// below it, or on a narrow screen under the list, one line for each of the first two.
	Preview []Excerpt `json:"preview,omitempty"`
}

// Excerpt is one text of an Option's Preview, under its label.
type Excerpt struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

// Differ says a field's choice must not repeat the choice made in the field Key, with Message as the complaint.
type Differ struct {
	Key     string `json:"key"`
	Message string `json:"message"`
}

// Field is one question. Value, Values and Yes carry the answer offered first and, when the form is done, the one given.
// Two fields on different pages may share a Key: they then share the answer, and the first one's offer is the initial.
type Field struct {
	Key         string   `json:"key"`
	Kind        Kind     `json:"kind"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Options     []Option `json:"options,omitempty"`
	Value       string   `json:"value,omitempty"`
	Values      []string `json:"values,omitempty"`
	Yes         bool     `json:"yes,omitempty"`
	// Affirmative and Negative label a Confirm's two answers; empty means Yes and No.
	Affirmative string `json:"affirmative,omitempty"`
	Negative    string `json:"negative,omitempty"`
	// Lines is the height of a Text field, and at most how many options of a Search show at once (the rest scroll).
	Lines int `json:"lines,omitempty"`
	// Required, when set, is the complaint for an empty answer: a blank Input or Text, or a MultiSelect with nothing picked.
	Required string `json:"required,omitempty"`
	// Differs lists fields whose choice this one must not repeat.
	Differs []Differ `json:"differs,omitempty"`
	// Check names a check the helper runs on the answer; see Check.
	Check string `json:"check,omitempty"`
	// Header is a line shown above a Search's options, such as the names of the columns its labels are laid out in.
	Header string `json:"header,omitempty"`
	// Placeholder is what a Search's empty box says.
	Placeholder string `json:"placeholder,omitempty"`
	// Multi lets a Search take several options: Values offers the ones ticked first and carries the answer.
	Multi bool `json:"multi,omitempty"`
	// Ordered numbers what a Multi Search has ticked and answers in the order ticked, for a choice whose order matters.
	Ordered bool `json:"ordered,omitempty"`
}

// When shows a group only while the field Key holds one of Is, or none of IsNot, and And (if any) holds too.
type When struct {
	Key   string   `json:"key"`
	Is    []string `json:"is,omitempty"`
	IsNot []string `json:"is_not,omitempty"`
	And   *When    `json:"and,omitempty"`
}

// Group is one page of a form.
type Group struct {
	Fields []Field `json:"fields"`
	When   *When   `json:"when,omitempty"`
}

// Form is what the user is asked, page by page, on the alternate screen. A form with an Accordion shows that instead.
type Form struct {
	Name      string     `json:"name"`
	Groups    []Group    `json:"groups"`
	Accordion *Accordion `json:"accordion,omitempty"`
	Steps     *Steps     `json:"steps,omitempty"`
}

// Steps shows a sequence one step a screen, on the alternate screen: a strip of tabs on top says where the reader
// is, left and right move between the steps, and up and down scroll the one shown. Every text is already laid out
// for the terminal, colours included.
type Steps struct {
	// Title heads the strip.
	Title string `json:"title,omitempty"`
	Items []Step `json:"items"`
	// Keys are actions offered besides moving: pressing one closes the view and answers with its Key.
	Keys []Action `json:"keys,omitempty"`
	// Accent and Dim are the escapes for the title and the key help, so the view matches the caller's theme.
	Accent string `json:"accent,omitempty"`
	Dim    string `json:"dim,omitempty"`
}

// Step is one screen of Steps.
type Step struct {
	// Tab names the step on the strip, in a word or a number. Typing a number jumps to the step it names; a step
	// named in a word is reached by moving, and the first one with o.
	Tab string `json:"tab"`
	// Group heads the tabs that share it on the strip, when there is room.
	Group string `json:"group,omitempty"`
	// Color is the escape its tab is drawn in, and Status what the strip says beside the count while it is shown.
	Color  string `json:"color,omitempty"`
	Status string `json:"status,omitempty"`
	Body   string `json:"body,omitempty"`
}

// ShowSteps runs the steps and returns the Action key the user pressed to close them, or "" for q. It refuses, with
// ErrOldHelper, a helper that knows no steps.
func ShowSteps(name string, s Steps) (string, error) {
	if err := needProtocol(name, stepsProtocol); err != nil {
		return "", err
	}
	answers, err := Run(Form{Name: name, Steps: &s})
	if err != nil {
		return "", err
	}
	return answers.String(AccordionKey), nil
}

// Accordion shows a long text as sections the user opens and closes, one row each, on the alternate screen. Every
// text is already laid out for the terminal, colours included; the helper only arranges and scrolls it.
type Accordion struct {
	// Intro is shown above the sections, Outro below them.
	Intro string    `json:"intro,omitempty"`
	Outro string    `json:"outro,omitempty"`
	Items []Section `json:"items"`
	// Open opens every section at the start.
	Open bool `json:"open,omitempty"`
	// Keys are actions offered besides moving and opening: pressing one closes the view and answers with its Key.
	Keys []Action `json:"keys,omitempty"`
	// Accent and Dim are the escapes for the cursor and the key help, so the view matches the caller's theme.
	Accent string `json:"accent,omitempty"`
	Dim    string `json:"dim,omitempty"`
	// Edits lets the user mark changes before acting: rewrite or delete a Note, or ask about a Note, a section or the
	// whole text. Nothing is sent until KeySend; the view then closes and answers with the Changes, in the order made.
	Edits bool `json:"edits,omitempty"`
	// Warn is the escape for what needs attention, such as unsent changes.
	Warn string `json:"warn,omitempty"`
	// Root is the directory a Note's Path is under, so the view can open the file in the user's editor.
	Root string `json:"root,omitempty"`
	// Outline is the width of a pane beside the sections that lists every section and note on one line each, for a
	// terminal wide enough to hold both; the texts are then laid out for what is left. Zero shows no pane.
	Outline int `json:"outline,omitempty"`
	// Focus is the ID of the note the cursor starts on, and Viewed the IDs of the notes already marked as read: what
	// the view answered with FocusKey and ViewedKey the last time, so it opens again where the user left it.
	Focus  string   `json:"focus,omitempty"`
	Viewed []string `json:"viewed,omitempty"`
	// Explain is the question KeyExplain asks about the note under the cursor and sends at once; empty offers no such key.
	Explain string `json:"explain,omitempty"`
}

// Action is a key an Accordion offers, shown in its key help as "Key Label".
type Action struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Group heads the actions that share it in the list of ways to finish, such as "Post as" or "Or"; the first group
	// is "Post as" when none is given.
	Group string `json:"group,omitempty"`
	// Keeps says the key takes the marked rewrites and deletions with it, to apply to what it posts. A key without it
	// does nothing with them, so the view warns before it drops them.
	Keeps bool `json:"keeps,omitempty"`
	// Footer lists the key in the view's own key line too, not only among the ways to finish.
	Footer bool `json:"footer,omitempty"`
}

// Section is one row of an Accordion: its title and summary on the row, its body under it while it is open.
type Section struct {
	Title   string `json:"title"`
	Summary string `json:"summary,omitempty"`
	Body    string `json:"body,omitempty"`
	// Open shows the section open at the start.
	Open bool `json:"open,omitempty"`
	// Notes are shown under Body while the section is open. In an Accordion with Edits each one can be picked, then
	// rewritten, deleted or asked about.
	Notes []Note `json:"notes,omitempty"`
	// Link is where the section's title leads, as a URL the terminal can open (OSC 8).
	Link string `json:"link,omitempty"`
	// Targets are places in Body a click goes from to a note, such as a function drawn on a map of the code.
	Targets []Target `json:"targets,omitempty"`
}

// Target is a place in a Section's Body that leads to a note: on line Line of the Body, counted from 0, the columns
// From up to To, counted in cells from the Body's left edge. A click there puts the cursor on the note Note.
type Target struct {
	Line int    `json:"line"`
	From int    `json:"from"`
	To   int    `json:"to"`
	Note string `json:"note"`
}

// Note is one part of a section the user can act on, such as one finding of a review.
type Note struct {
	ID   string `json:"id"`
	Body string `json:"body"`
	// Raw is the text offered for rewriting; a note without it can be deleted or asked about, not rewritten.
	Raw string `json:"raw,omitempty"`
	// Label names the note in the key help and in a question about it, such as its place in the code.
	Label string `json:"label,omitempty"`
	// Path and Line are the file the note is about, under the Accordion's Root, and the line in it: KeyOpen opens it
	// there in the user's editor. Link is the same place as a URL: the Label, where the Body shows it, leads there
	// (OSC 8), and KeyOpen opens it when there is no Path.
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`
	Link string `json:"link,omitempty"`
	// Blocking marks a note the reader must not miss: the outline shows it apart and KeyBlocking jumps to the next one.
	Blocking bool `json:"blocking,omitempty"`
	// More is what else the note can show on a key, such as more of the code around it.
	More []More `json:"more,omitempty"`
}

// More is a text a Note shows when its Key is pressed, and puts away when it is pressed again. With Swap it takes the
// Body's place (the same finding with more code); without, it is shown under the Body (where the code is used).
type More struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Body  string `json:"body"`
	Swap  bool   `json:"swap,omitempty"`
}

// ChangeKind is what a Change does.
type ChangeKind string

// The kinds of change.
const (
	ChangeEdit   ChangeKind = "edit"
	ChangeDelete ChangeKind = "delete"
	ChangeAsk    ChangeKind = "ask"
)

// Change is one change the user marked in an Accordion with Edits. Note names the note it is about; an ask with no
// Note is about Section (its plain title), or about the whole text when that is empty too.
type Change struct {
	Kind    ChangeKind `json:"kind"`
	Note    string     `json:"note,omitempty"`
	Section string     `json:"section,omitempty"`
	Text    string     `json:"text,omitempty"`
}

// AccordionKey is the answer key that holds the Action key the user pressed, empty when they left with q, and
// ChangesKey the one that holds the Changes, as JSON: all of them with KeySend, the rewrites and deletions with an
// Action key that Keeps them, to be applied to what that key posts.
const (
	AccordionKey = "key"
	ChangesKey   = "changes"
	// FocusKey holds the ID of the note the cursor was on when the view closed, and ViewedKey, in Values, the IDs of
	// the notes the user marked as read.
	FocusKey  = "focus"
	ViewedKey = "viewed"
)

// The keys an Accordion handles itself and that its Actions must not take.
const (
	KeyOpen     = "o" // open the note's code in the editor, or its link
	KeyExplain  = "E" // ask the Accordion's Explain question about the note and send it
	KeyBlocking = "B" // jump to the next blocking note
)

// KeySend is the key that sends the marked changes in an Accordion with Edits.
const KeySend = "s"

// Show runs an accordion and returns the Action key the user pressed to close it, or "" for q, with the Changes when
// that key is KeySend.
func Show(name string, a Accordion) (string, []Change, error) {
	shown, err := ShowAll(name, a)
	return shown.Key, shown.Changes, err
}

// Shown is what an accordion answered when it closed: the Action key pressed ("" for q), the Changes that go with
// it, the note the cursor was on and the notes marked as read.
type Shown struct {
	Key     string
	Changes []Change
	Focus   string
	Viewed  []string
}

// ShowAll is Show with everything the view answered.
func ShowAll(name string, a Accordion) (Shown, error) {
	if a.Edits || slices.ContainsFunc(a.Items, func(s Section) bool { return len(s.Notes) > 0 }) {
		// An older helper knows no notes and no edits: it would show empty rows and no way to send. Say so instead.
		if err := needProtocol(name, editsProtocol); err != nil {
			return Shown{}, err
		}
	}
	answers, err := Run(Form{Name: name, Accordion: &a})
	if err != nil {
		return Shown{}, err
	}
	shown := Shown{Key: answers.String(AccordionKey), Focus: answers.String(FocusKey), Viewed: answers.Strings(ViewedKey)}
	if raw := answers.String(ChangesKey); raw != "" {
		if err := json.Unmarshal([]byte(raw), &shown.Changes); err != nil {
			return Shown{}, fmt.Errorf("%s: decoding the changes: %w", name, err)
		}
	}
	return shown, nil
}

// Protocol is the version of what codeforge sends codeforge-forms: 2 added an Accordion's Notes, Edits and Changes,
// 3 the Search field, 4 the rewrite of a note of several lines, 5 the Changes with any Action key, not only KeySend, 6 the grouped Search, 7 the Steps,
// 8 an Accordion's search, jumps, outline, a Note's place, More and marks as read (an older helper shows the same
// review without them), 9 a Section's Targets (an older helper shows the same body, with nothing to click), 10 an
// Option's Preview (an older helper shows the same list without it). The helper answers ProtocolFlag with its own, and one that cannot is 1.
const (
	Protocol       = 10
	editsProtocol  = 5 // 4 rewrites a note of several lines; 5 answers the rewrites and deletions with any key
	searchProtocol = 3
	pickerProtocol = 6 // a Search with grouped options, or one that takes several
	stepsProtocol  = 7
)

// needProtocol refuses, with ErrOldHelper, a form that needs protocol p when the helper is older. With no helper it
// says nothing: Run reports that.
func needProtocol(name string, p int) error {
	if bin, err := Helper(); err == nil && protocolOf(bin) < p {
		return fmt.Errorf("%s: %w", name, ErrOldHelper)
	}
	return nil
}

// InstalledProtocol is the Protocol of the installed helper, 0 when there is none.
func InstalledProtocol() int {
	bin, err := Helper()
	if err != nil {
		return 0
	}
	return protocolOf(bin)
}

// OutlineProtocol is the first Protocol whose helper shows an Accordion's Outline.
const OutlineProtocol = 8

// ProtocolFlag asks the helper for its Protocol.
const ProtocolFlag = "--protocol"

// ErrOldHelper is returned when the helper is older than a form needs.
var ErrOldHelper = errors.New("codeforge-forms is older than codeforge and cannot show this view. Reinstall codeforge, or run `make install` in the codeforge checkout")

// protocolLimit bounds asking the helper for its protocol, which only prints a number.
const protocolLimit = 5 * time.Second

var protocols sync.Map // helper path, size and time -> its protocol

// protocolOf is helperProtocol, called through a variable: the probe keeps its own time limit rather than a caller's
// context, which most forms do not have.
var protocolOf = helperProtocol

// helperProtocol is the Protocol of the helper at bin; 1 when it cannot say. The answer is kept for that build of the
// helper, by its path, size and modification time, so each build is asked once (a broken one costs protocolLimit once,
// not on every view) and a helper replaced at the same path is asked again. A helper from before the flag treats it as
// any other launch: with no form on descriptor 3 it fails at once.
func helperProtocol(bin string) int {
	key := bin
	if info, err := os.Stat(bin); err == nil {
		key = fmt.Sprintf("%s\x00%d\x00%d", bin, info.Size(), info.ModTime().UnixNano())
	}
	if p, ok := protocols.Load(key); ok {
		if n, ok := p.(int); ok {
			return n
		}
	}
	// Its own limit, not a caller's context: the forms that ask have none, and the probe must never hang them.
	ctx, cancel := context.WithTimeout(context.Background(), protocolLimit)
	defer cancel()
	p := 1
	if out, err := exec.CommandContext(ctx, bin, ProtocolFlag).Output(); err == nil {
		// The number is the last line, so a wrapper that prints something first still answers.
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if n, err := strconv.Atoi(strings.TrimSpace(lines[len(lines)-1])); err == nil {
			p = n
		}
	}
	protocols.Store(key, p)
	return p
}

// Answer is what the user gave for one field.
type Answer struct {
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`
	Yes    bool     `json:"yes,omitempty"`
}

// Answers holds the answers by field key.
type Answers map[string]Answer

// String is the answer to a Select, Input or Text field.
func (a Answers) String(key string) string { return a[key].Value }

// Strings is the answer to a MultiSelect field.
func (a Answers) Strings(key string) []string { return a[key].Values }

// Bool is the answer to a Confirm field.
func (a Answers) Bool(key string) bool { return a[key].Yes }

// Page makes a one-page form.
func Page(name string, fields ...Field) Form {
	return Form{Name: name, Groups: []Group{{Fields: fields}}}
}

// ErrAborted is returned when the user leaves a form without answering (Esc or Ctrl+C).
var ErrAborted = errors.New("cancelled")

// ErrNoHelper is returned when the codeforge-forms program cannot be found.
var ErrNoHelper = errors.New("codeforge-forms is not installed next to codeforge. Built from source? Run `make install` in the codeforge checkout (go install alone leaves it out). Otherwise reinstall codeforge, or set CODEFORGE_FORMS to its path")

// HelperEnv names the environment variable that points at the helper, for installs that keep it elsewhere.
const HelperEnv = "CODEFORGE_FORMS"

// HelperName is the helper's file name.
const HelperName = "codeforge-forms"

// Helper finds the codeforge-forms program: HelperEnv, then next to the running executable, then on PATH.
func Helper() (string, error) {
	if p := os.Getenv(HelperEnv); p != "" {
		return p, nil
	}
	if self, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(self), HelperName)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	if p, err := exec.LookPath(HelperName); err == nil {
		return p, nil
	}
	return "", ErrNoHelper
}

// The helper reads the form on descriptor 3 and writes the answers on 4 (the first two ExtraFiles); the terminal stays
// on 0, 1 and 2. AbortedExit is how it reports a form the user left.
const AbortedExit = 2

// Run asks the form at the terminal and returns the answers. A form the user leaves is ErrAborted.
func Run(f Form) (Answers, error) {
	bin, err := Helper()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	spec, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("%s: encoding the form: %w", f.Name, err)
	}
	specR, specW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	answersR, answersW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	cmd := exec.Command(bin) //nolint:noctx // The form runs for as long as the user takes; a signal ends both processes.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{specR, answersW}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: starting %s: %w", f.Name, bin, err)
	}
	// The child holds its ends now; closing ours lets it see the end of the form and lets us see the end of the answers.
	_ = specR.Close()
	_ = answersW.Close()
	sent := make(chan error, 1)
	go func() {
		_, err := specW.Write(spec)
		sent <- errors.Join(err, specW.Close())
	}()
	data, readErr := io.ReadAll(answersR)
	_ = answersR.Close()
	if err := cmd.Wait(); err != nil {
		if sendErr := <-sent; sendErr != nil {
			return nil, fmt.Errorf("%s: sending the form: %w", f.Name, sendErr)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == AbortedExit {
			return nil, fmt.Errorf("%s: %w", f.Name, ErrAborted)
		}
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	if readErr != nil {
		return nil, fmt.Errorf("%s: reading the answers: %w", f.Name, readErr)
	}
	var answers Answers
	if err := json.Unmarshal(data, &answers); err != nil {
		return nil, fmt.Errorf("%s: decoding the answers: %w", f.Name, err)
	}
	return answers, nil
}

// Ask asks one question and returns its answer.
func Ask(name string, field Field) (Answer, error) {
	if field.Key == "" {
		field.Key = "answer"
	}
	if field.Kind == Search {
		need := searchProtocol
		if field.Multi || slices.ContainsFunc(field.Options, func(o Option) bool { return o.Group != "" }) {
			need = pickerProtocol
		}
		if err := needProtocol(name, need); err != nil {
			return Answer{}, err
		}
	}
	answers, err := Run(Page(name, field))
	if err != nil {
		return Answer{}, err
	}
	return answers[field.Key], nil
}

// Choose asks the user to pick one of options; initial is the one offered first.
func Choose(title, description string, options []Option, initial string) (string, error) {
	a, err := Ask(title, Field{Kind: Select, Title: title, Description: description, Options: options, Value: initial})
	return a.Value, err
}

// Pick asks the user to pick one of options on the grouped picker: each option under its Group, its Detail in a
// second column, header naming the two columns with a tab between. A helper too old for the picker shows a plain menu.
func Pick(title, description, header string, options []Option, initial string) (string, error) {
	a, err := Ask(title, Field{Kind: Search, Title: title, Description: description, Header: header, Options: options, Value: initial})
	if errors.Is(err, ErrOldHelper) {
		plain := make([]Option, len(options))
		for i, o := range options {
			plain[i] = Option{Label: o.Label, Value: o.Value}
			if o.Detail != "" {
				plain[i].Label += ": " + o.Detail
			}
		}
		return Choose(title, description, plain, initial)
	}
	return a.Value, err
}

// YesNo asks a yes or no question.
func YesNo(title, description string) (bool, error) {
	a, err := Ask(title, Field{Kind: Confirm, Title: title, Description: description})
	return a.Yes, err
}

// Check names.
const (
	// CheckPaths requires every comma-separated path in the answer to exist.
	CheckPaths = "paths"
)

// ErrUnknownCheck is returned for a Check name this version does not know.
var ErrUnknownCheck = errors.New("unknown check")

// ComplaintError is a validation message shown to the user as it is, next to the field.
type ComplaintError string

func (c ComplaintError) Error() string { return string(c) }

// Validate runs the field's declared checks on an answer; the helper calls it as the user types and before moving on.
func Validate(f Field, value string, values []string) error {
	switch f.Kind {
	case Input, Text:
		if f.Required != "" && strings.TrimSpace(value) == "" {
			return ComplaintError(f.Required)
		}
	case MultiSelect:
		if f.Required != "" && len(values) == 0 {
			return ComplaintError(f.Required)
		}
	case Select, Confirm:
	}
	if f.Check == "" {
		return nil
	}
	return RunCheck(f.Check, value)
}

// RunCheck runs the named check on value.
func RunCheck(name, value string) error {
	if name != CheckPaths {
		return fmt.Errorf("%w: %s", ErrUnknownCheck, name)
	}
	for _, p := range strings.Split(value, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

// Shown reports whether a group is shown given the answers so far.
func (w *When) Shown(current func(key string) string) bool {
	if w == nil {
		return true
	}
	v := current(w.Key)
	for _, no := range w.IsNot {
		if v == no {
			return false
		}
	}
	if len(w.Is) > 0 && !slices.Contains(w.Is, v) {
		return false
	}
	return w.And.Shown(current)
}

// Interactive reports whether a person is at the terminal: both standard input and output are one.
func Interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// Agreed asks a yes/no question and reports whether the answer was yes. With nobody to ask, or when the question
// cannot be asked, it is no.
func Agreed(question string) bool {
	if !Interactive() {
		return false
	}
	ok, err := YesNo(question, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeforge:", err)
		return false
	}
	return ok
}

// AskTrust asks whether to trust what description shows, with Skip as the other answer.
func AskTrust(title, description string) (bool, error) {
	a, err := Ask("trust prompt", Field{Kind: Confirm, Title: title, Description: description, Affirmative: "Trust it", Negative: "Skip"})
	return a.Yes, err
}
