package src

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// A Jira key: the project's key, a dash, the number (ENG-142). Anything else is no Jira ticket.
var jiraKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]+-[0-9]+$`)

const (
	// acliTimeout bounds each acli call: a ticket is context, never worth holding the launch for.
	acliTimeout = 15 * time.Second
	// maxTicketText keeps a long ticket from crowding out the task.
	maxTicketText = 12000
)

var (
	errNoACLI       = errors.New("acli is not installed")
	errACLISignedIn = errors.New("acli is not signed in to Jira; run acli jira auth login")
	errNotJiraKey   = errors.New("not a Jira key")
)

// acliRun runs acli and returns what it printed; tests replace it.
var acliRun = func(ctx context.Context, args ...string) ([]byte, error) {
	bin, err := exec.LookPath("acli")
	if err != nil {
		return nil, errNoACLI
	}
	ctx, cancel := context.WithTimeout(ctx, acliTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).Output() //nolint:gosec // the Atlassian CLI, with a checked Jira key
	if err != nil {
		return nil, fmt.Errorf("acli %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// jiraIssue is the part of acli's JSON a task needs. Description is plain text, or Atlassian Document Format.
type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Status      jiraName        `json:"status"`
		IssueType   jiraName        `json:"issuetype"`
		Priority    jiraName        `json:"priority"`
		Labels      []string        `json:"labels"`
	} `json:"fields"`
}

// jiraName is a Jira field that is an object with a name: a status, an issue type, a priority.
type jiraName struct {
	Name string `json:"name"`
}

// fetchTicket reads a Jira ticket with acli, where it is installed and signed in, and returns it as text for the task.
func fetchTicket(ctx context.Context, key string) (string, error) {
	if !jiraKey.MatchString(key) {
		return "", errNotJiraKey
	}
	if _, err := acliRun(ctx, "jira", "auth", "status"); err != nil {
		if errors.Is(err, errNoACLI) {
			return "", err
		}
		return "", fmt.Errorf("%w (%w)", errACLISignedIn, err) // most likely signed out; the cause says if not
	}
	out, err := acliRun(ctx, "jira", "workitem", "view", key, "--json")
	if err != nil {
		return "", err
	}
	var issue jiraIssue
	if err := json.Unmarshal(out, &issue); err != nil {
		return "", fmt.Errorf("reading acli's answer for %s: %w", key, err)
	}
	return ticketText(key, issue), nil
}

// ticketText lays the ticket out for the agent: what it is, then its description.
func ticketText(key string, issue jiraIssue) string {
	f := issue.Fields
	var about []string
	for _, s := range []string{f.IssueType.Name, f.Status.Name} {
		if s != "" {
			about = append(about, s)
		}
	}
	if f.Priority.Name != "" {
		about = append(about, "priority "+f.Priority.Name)
	}
	if len(f.Labels) > 0 {
		about = append(about, "labels "+strings.Join(f.Labels, ", "))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", key, strings.TrimSpace(f.Summary))
	if len(about) > 0 {
		fmt.Fprintf(&b, " (%s)", strings.Join(about, "; "))
	}
	if d := strings.TrimSpace(descriptionText(f.Description)); d != "" {
		b.WriteString("\n\n" + d)
	}
	text := b.String()
	if len(text) > maxTicketText {
		cut := maxTicketText
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut-- // never half a character
		}
		text = text[:cut] + "\n[cut: the ticket is longer; read the rest with acli jira workitem view " + key + "]"
	}
	return text
}

// descriptionText turns a description into plain text: a string as it is, an ADF document by its text, with a line
// per block and "- " before each list item.
func descriptionText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var doc adfNode
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	var b strings.Builder
	doc.write(&b)
	return strings.TrimSpace(adfBlankRuns.ReplaceAllString(b.String(), "\n\n"))
}

var adfBlankRuns = regexp.MustCompile(`\n{3,}`)

// adfNode is one node of an Atlassian Document Format tree.
type adfNode struct {
	Type string `json:"type"`
	Text string `json:"text"`
	// Attrs holds the text of a mention, an emoji, a link card or a status: they carry no text node.
	Attrs struct {
		Text      string `json:"text"`
		ShortName string `json:"shortName"` //nolint:tagliatelle // Atlassian's own key
		URL       string `json:"url"`
	} `json:"attrs"`
	Content []adfNode `json:"content"`
}

func (n adfNode) write(b *strings.Builder) {
	switch n.Type {
	case "text":
		b.WriteString(n.Text)
		return
	case "hardBreak":
		b.WriteString("\n")
		return
	case "mention", "status":
		b.WriteString(n.Attrs.Text)
		return
	case "emoji":
		b.WriteString(n.Attrs.ShortName)
		return
	case "inlineCard", "blockCard":
		b.WriteString(n.Attrs.URL)
		return
	case "listItem":
		b.WriteString("- ")
	case "codeBlock":
		b.WriteString("```\n")
	}
	for _, c := range n.Content {
		c.write(b)
	}
	switch n.Type {
	case "codeBlock":
		b.WriteString("\n```\n\n")
	case "paragraph", "heading", "blockquote", "rule":
		b.WriteString("\n\n")
	case "listItem":
		b.WriteString("\n")
	}
}
