package src

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/forms"
	"github.com/codeliter/codeforge/src/fsutil"
	"github.com/codeliter/codeforge/src/guard"
	"github.com/codeliter/codeforge/src/modelcatalog"
	"github.com/codeliter/codeforge/src/modelconfig"
)

// What the setup checklist offers besides its steps.
const (
	setupAll  = "all"
	setupDone = "done"
)

// errPersonaNext ends the checklist so the persona is set up next, by init.
var errPersonaNext = errors.New("persona next")

// setupStep is one row of the setup checklist: what it found, and how to put it right.
type setupStep struct {
	key, title, status string
	ok                 bool
	// run puts the step right; nil when there is nothing to do here, or it waits on an earlier step.
	run func(context.Context) error
}

// setupEnv is what the checklist reads and runs, so tests can stand in for the machine.
type setupEnv struct {
	home string
	out  io.Writer
	// empryo is Empryo's binary, "" while it is not installed.
	empryo    func() string
	providers func(ctx context.Context, bin string) []providerStatus
	git, gh   func() check
	ide       func() (chosen string, found []foundIDE)
	persona   func() (global, repo bool, root string)
	brew      bool
}

// setupSteps is the checklist as it stands: each step says what it found, and the ones not done say what would fix them.
func setupSteps(ctx context.Context, env setupEnv) []setupStep {
	bin := env.empryo()
	var steps []setupStep
	if bin == "" {
		steps = append(steps, setupStep{key: "empryo", title: "Empryo", status: "not installed; installs with its official installer", run: func(ctx context.Context) error {
			_, err := installEmpryo(ctx, filepath.Join(env.home, ".empryo"), setupOptions{out: env.out})
			return err
		}})
	} else {
		steps = append(steps, setupStep{key: "empryo", title: "Empryo", status: "installed", ok: true})
	}

	needsEmpryo := "waits for Empryo"
	var ready []string
	if bin != "" {
		for _, p := range env.providers(ctx, bin) {
			if p.ready {
				ready = append(ready, p.name)
			}
		}
	}
	connect := setupStep{key: "providers", title: "Model providers", status: needsEmpryo}
	if bin != "" {
		connect.run = func(ctx context.Context) error { return connectProviders(ctx, env, bin) }
		connect.status, connect.ok = "connected: "+strings.Join(ready, ", ")+"; Enter connects another", true
		if len(ready) == 0 {
			connect.status, connect.ok = "none connected; sign in to a subscription or add an API key", false
		}
	}
	steps = append(steps, connect)

	cfg, cfgErr := config.ReadFile(env.home)
	order := setupStep{key: "order", title: "Provider order", status: "waits for a connected provider"}
	models := setupStep{key: "models", title: "Models", status: "waits for a connected provider"}
	if len(ready) > 0 {
		order.ok = true
		order.status = "Empryo's own order; Enter sets a primary provider and backups"
		if cfgErr == nil && cfg.Providers != nil && cfg.Providers.Primary != "" {
			order.status = strings.Join(append([]string{cfg.Providers.Primary}, cfg.Providers.Backups()...), " → ")
		}
		order.run = func(ctx context.Context) error {
			return modelconfig.RunProvider(ctx, env.home, bin, []string{"configure"}, env.out)
		}
		item := doctorModels(env.home, "")
		models.ok, models.status = item.ok, strings.Split(item.note, ";")[0]
		models.run = func(ctx context.Context) error { return chooseSetupModels(ctx, env, bin, item.ok) }
	}
	steps = append(steps, order, models)

	gitCheck := env.git()
	git := setupStep{key: "git", title: "Git", status: gitCheck.note, ok: gitCheck.ok}
	switch {
	case gitCheck.ok:
	case env.brew:
		git.status += "; Enter installs it with Homebrew"
		git.run = func(ctx context.Context) error { return runAttached(ctx, env.out, "brew", "install", "git") }
	default:
		git.run = func(context.Context) error {
			return errInstallYourself("Git 2.54 or newer", "https://git-scm.com/downloads")
		}
	}
	steps = append(steps, git)

	ghCheck := env.gh()
	gh := setupStep{key: "gh", title: "GitHub CLI", status: ghCheck.note, ok: ghCheck.ok}
	switch {
	case ghCheck.ok:
	case strings.HasPrefix(ghCheck.note, "not signed in"):
		gh.status = "not signed in; Enter runs gh auth login"
		gh.run = func(ctx context.Context) error { return runAttached(ctx, env.out, "gh", "auth", "login") }
	case !env.brew:
		gh.run = func(context.Context) error { return errInstallYourself("the GitHub CLI", "https://cli.github.com") }
	default:
		gh.status = "not installed; Enter installs it with Homebrew, then signs in"
		gh.run = func(ctx context.Context) error {
			if err := runAttached(ctx, env.out, "brew", "install", "gh"); err != nil {
				return err
			}
			return runAttached(ctx, env.out, "gh", "auth", "login")
		}
	}
	steps = append(steps, gh)

	chosen, found := env.ide()
	ide := setupStep{key: "ide", title: "IDE", status: "none found; codeforge open needs one", ok: false}
	switch {
	case chosen != "":
		ide.ok, ide.status = true, chosen
	case len(found) == 1:
		ide.ok, ide.status = true, found[0].Name
	case len(found) > 1:
		ide.status = "several installed; pick the one changes open in"
	}
	if len(found) > 0 {
		ide.run = func(context.Context) error { return pickSetupIDE(env, found) }
	}
	steps = append(steps, ide)

	global, repo, root := env.persona()
	persona := setupStep{key: "persona", title: "Persona", ok: global || repo, run: func(context.Context) error { return errPersonaNext }}
	switch {
	case repo:
		persona.status = "set for this repository; Enter learns again"
	case global:
		persona.status = "your global persona"
		if root != "" {
			persona.status += "; Enter learns this repository's too"
		}
	default:
		persona.status = "not learned yet; Enter learns how you work from your Git history"
	}
	steps = append(steps, persona)
	return steps
}

// setupField is the checklist screen: the steps still to do, then the ready ones, and what Enter on each does.
func setupField(steps []setupStep, note string) forms.Field {
	left := 0
	var todo, ready []forms.Option
	value := ""
	for _, s := range steps {
		if s.ok {
			ready = append(ready, forms.Option{Label: s.title, Detail: s.status, Value: s.key, Group: "Ready"})
			continue
		}
		if s.run != nil {
			left++
			if value == "" {
				value = s.key
			}
		}
		todo = append(todo, forms.Option{Label: s.title, Detail: s.status, Value: s.key, Group: "To do"})
	}
	var options []forms.Option
	if left > 1 {
		options = append(options, forms.Option{Label: "Set up everything left", Detail: fmt.Sprintf("%d steps, one after another", left), Value: setupAll, Group: "Start"})
		value = setupAll
	}
	options = slices.Concat(options, todo, ready)
	done := "everything is ready"
	if left > 0 {
		done = fmt.Sprintf("%d steps left; codeforge setup comes back to them", left)
	}
	options = append(options, forms.Option{Label: "Done", Detail: done, Value: setupDone, Group: "Then"})
	if value == "" {
		value = setupDone
	}
	description := "Enter on a step sets it up; a ready one can be changed too. Esc leaves; nothing is lost."
	if note != "" {
		description = note
	}
	return forms.Field{Kind: forms.Search, Title: "Set up codeforge", Description: description, Header: "Step\tStatus", Options: options, Value: value}
}

// runSetupHub shows the checklist until the user is done. It reports whether the persona is to be set up next.
func runSetupHub(ctx context.Context, env setupEnv) (bool, error) {
	note := ""
	for {
		steps := setupStepsFor(ctx, env)
		choice, err := setupAsk("setup", setupField(steps, note))
		if errors.Is(err, forms.ErrAborted) || err == nil && choice.Value == setupDone {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		note = ""
		tried := map[string]bool{}
		for {
			// Read again before each step: one changes what the next finds (a provider signed in has models).
			i := slices.IndexFunc(steps, func(s setupStep) bool {
				if choice.Value == setupAll {
					return !s.ok && s.run != nil && !tried[s.key]
				}
				return s.key == choice.Value && s.run != nil && !tried[s.key]
			})
			if i < 0 {
				break
			}
			s := steps[i]
			tried[s.key] = true
			fmt.Fprintf(env.out, "\n── %s ──\n", s.title)
			err := s.run(ctx)
			if errors.Is(err, errPersonaNext) {
				return true, nil
			}
			if err != nil && !errors.Is(err, forms.ErrAborted) {
				note = s.title + " is not done: " + err.Error()
			}
			steps = setupStepsFor(ctx, env)
		}
	}
}

// setupAsk asks one checklist question, and setupStepsFor reads the checklist; tests replace them.
var (
	setupAsk      = forms.Ask
	setupStepsFor = setupSteps
)

const providerListTimeout = 20 * time.Second

// providerStatus is one provider in Empryo's listing.
type providerStatus struct {
	name, status, env string
	ready             bool
}

// A provider's name is lowercase, so a header or a note in the listing is never taken for one.
var providerListLine = regexp.MustCompile(`^([a-z0-9][a-z0-9_.-]*)\s+(.+?)(?:\s+\((\S+)\))?$`)

// parseProviderList reads every provider out of `empryo --list-providers`: its name, status and key variable.
func parseProviderList(list string) []providerStatus {
	var out []providerStatus
	for line := range strings.SplitSeq(list, "\n") {
		m := providerListLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		out = append(out, providerStatus{name: m[1], status: m[2], env: m[3], ready: strings.HasPrefix(m[2], "Ready")})
	}
	return out
}

// listProviders asks Empryo for every provider and its status, giving up after a while so the checklist never hangs.
func listProviders(ctx context.Context, bin string) []providerStatus {
	ctx, cancel := context.WithTimeout(ctx, providerListTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--list-providers").Output() //nolint:gosec // Empryo's own binary
	if err != nil {
		return nil
	}
	return parseProviderList(string(out))
}

// providerOptions are the ways to connect a provider: a subscription signed in with a browser, or an API key.
func providerOptions(list []providerStatus) []forms.Option {
	var options []forms.Option
	for _, p := range loginProviders {
		options = append(options, forms.Option{Label: p, Detail: "sign in with your browser", Value: "login:" + p, Group: "Subscription"})
	}
	for _, p := range list {
		if p.name == "subscriptions" { // the signed-in subscriptions, together; each is signed in above
			continue
		}
		detail := "add an API key"
		if p.ready {
			detail = "ready; Enter replaces the key"
		}
		if p.env != "" {
			detail += " (or set " + p.env + ")"
		}
		options = append(options, forms.Option{Label: p.name, Detail: detail, Value: "key:" + p.name, Group: "API key"})
	}
	return options
}

// connectProviders signs in to subscriptions and saves API keys until the user is done.
func connectProviders(ctx context.Context, env setupEnv, bin string) error {
	note := ""
	for {
		list := env.providers(ctx, bin)
		var ready []string
		for _, p := range list {
			if p.ready {
				ready = append(ready, p.name)
			}
		}
		description := "Connect every provider you pay for: codeforge picks models across them, and backs one up with another."
		if len(ready) > 0 {
			description = "Connected: " + strings.Join(ready, ", ") + ". " + description
		}
		if note != "" {
			description = note + " " + description
		}
		options := append(providerOptions(list), forms.Option{Label: "Done", Detail: "back to the checklist", Value: setupDone, Group: "Then"})
		value := options[0].Value
		if len(ready) > 0 {
			value = setupDone
		}
		choice, err := setupAsk("providers", forms.Field{Kind: forms.Search, Title: "Connect model providers", Description: description, Header: "Provider\tHow", Options: options, Value: value})
		if err != nil || choice.Value == setupDone {
			return err
		}
		kind, name, _ := strings.Cut(choice.Value, ":")
		if kind == "login" {
			err = runAttached(ctx, env.out, bin, "--login", name)
		} else {
			err = saveProviderKey(ctx, env, bin, name)
		}
		// Connecting changes which models there are, so the saved list is rebuilt on the next launch.
		modelcatalog.ClearCache(env.home)
		note = "Connected " + name + "."
		if err != nil {
			note = name + " is not connected: " + err.Error() + "."
		}
	}
}

// errInstallYourself says what to install by hand where codeforge cannot.
func errInstallYourself(what, where string) error {
	return fmt.Errorf("%w: install %s from %s, then choose this step again", errSetupIncomplete, what, where)
}

// errNoKey says the key prompt was left empty.
var errNoKey = errors.New("no key given")

// saveProviderKey reads an API key without showing it and hands it to Empryo, which stores it.
func saveProviderKey(ctx context.Context, env setupEnv, bin, provider string) error {
	fmt.Fprintf(env.out, "Paste the %s API key (hidden), then Enter: ", provider)
	key, err := readSecret()
	fmt.Fprintln(env.out)
	if err != nil {
		return err
	}
	return setProviderKey(ctx, env.out, bin, provider, string(key))
}

// setProviderKey hands a key to Empryo, which stores it. Empryo takes the key only as an argument, so on this machine
// it is in the process list for the moment the call takes, on every path: setup's prompt, provider key and the agent's
// request_secret alike. It stays out of the chat, the shell history and any command the agent writes.
func setProviderKey(ctx context.Context, out io.Writer, bin, provider, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errNoKey
	}
	cmd := exec.CommandContext(ctx, bin, "--set-key", provider, key) //nolint:gosec // Empryo's own binary, with the key the user gave
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("saving the key: %w", err)
	}
	return nil
}

// readSecret reads a line from the terminal without echoing it; tests replace it.
var readSecret = func() ([]byte, error) {
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	if err != nil {
		return nil, fmt.Errorf("reading the key: %w", err)
	}
	return b, nil
}

// chooseSetupModels offers the recommended models, or a choice for each role.
func chooseSetupModels(ctx context.Context, env setupEnv, bin string, chosen bool) error {
	options := []forms.Option{
		{Label: "Use the recommended models", Detail: "for the roles not chosen yet: the best connected model for each job", Value: "fill"},
		{Label: "Choose each role", Detail: "coder, reviewers, sizing and persona models, with what is suggested", Value: "configure"},
	}
	initial := "fill"
	if chosen {
		initial = "configure"
	}
	pick, err := forms.Choose("Which models should codeforge use?", "Every role can be changed later with codeforge model set.", options, initial)
	if err != nil {
		return err
	}
	return modelconfig.RunModels(ctx, env.home, bin, []string{pick})
}

// pickSetupIDE asks which IDE changes open in and remembers it, as codeforge open --ide does.
func pickSetupIDE(env setupEnv, found []foundIDE) error {
	options := make([]forms.Option, 0, len(found))
	for _, f := range found {
		options = append(options, forms.Option{Label: f.Name, Detail: strings.Join(f.Why, ", "), Value: f.ID})
	}
	pick, err := forms.Choose("Which IDE should changes open in?", "codeforge open and the walk-through use it.", options, found[0].ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.Dir(env.home), 0o700); err != nil { //nolint:mnd // private
		return fmt.Errorf("remembering the IDE: %w", err)
	}
	if err := fsutil.AtomicWriteFile(idePath(env.home), []byte(pick+"\n"), idePerm); err != nil {
		return fmt.Errorf("remembering the IDE: %w", err)
	}
	return nil
}

// runAttached runs a command on the user's terminal, for a sign-in or an install that asks its own questions.
func runAttached(ctx context.Context, out io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // a fixed installer or sign-in command
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// hostSetupEnv is the checklist on this machine.
func hostSetupEnv(ctx context.Context, home string, out io.Writer) setupEnv {
	empryoDir := filepath.Join(home, ".empryo")
	_, brewErr := exec.LookPath("brew")
	root := ""
	if wd, err := os.Getwd(); err == nil {
		if r, err := guard.RepoRoot(ctx, wd); err == nil {
			root = r
		}
	}
	return setupEnv{
		home: home, out: out, brew: brewErr == nil,
		empryo: func() string {
			bin, err := findEmpryo(empryoDir)
			if err != nil {
				return ""
			}
			return bin
		},
		providers: listProviders,
		git:       func() check { return checkGit(ctx) },
		gh:        func() check { return checkGH(ctx, empryoDir) },
		ide: func() (string, []foundIDE) {
			env := hostIDEEnv(home)
			found := findIDEs(env, cmp.Or(root, home))
			chosen := ""
			if i := slices.IndexFunc(found, func(f foundIDE) bool { return f.ID == env.chosen }); i >= 0 {
				chosen = found[i].Name
			}
			return chosen, found
		},
		persona: func() (bool, bool, string) {
			p, _ := readPersona(home) //nolint:errcheck // an unreadable persona is set up again
			repo := false
			if root != "" {
				shared, _ := loadRepoPersona(root)                    //nolint:errcheck // as above
				private, _ := loadPrivateRepoPersona(ctx, home, root) //nolint:errcheck // as above
				repo = shared != "" || private != ""
			}
			return len(p) > 0, repo, root
		},
	}
}
