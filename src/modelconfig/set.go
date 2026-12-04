package modelconfig

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/forms"
	"github.com/codeliter/codeforge/src/modelcatalog"
)

// What the picker talks to: the terminal and the connected catalog. Tests replace them.
var (
	setInteractive = forms.Interactive
	setAsk         = forms.Ask
	setCatalog     = modelcatalog.Connected
	setContexts    = modelcatalog.Contexts
)

// validateSet is config.Validate with model names compared as models, not as written: "claude-opus-5-5" and
// "subscriptions/claude-opus-5-5" are one model, so it must not be both the coder and the reviewer.
func validateSet(cfg config.Config) error {
	if err := config.Validate(cfg); err != nil {
		return err
	}
	same := func(a, b string) bool {
		return a != "" && b != "" && config.ModelReferenceKey(config.ModelName(a)) == config.ModelReferenceKey(config.ModelName(b))
	}
	if same(cfg.Model, cfg.Review.Model) {
		return fmt.Errorf("%w (%s)", config.ErrReviewerIsCoder, cfg.Review.Model)
	}
	for _, m := range cfg.Review.SecondOpinion {
		switch {
		case same(m, cfg.Review.Model):
			return fmt.Errorf("%w (%s)", config.ErrSecondOpinionIsReviewer, m)
		case same(m, cfg.Model):
			return fmt.Errorf("%w (%s)", config.ErrSecondOpinionIsCoder, m)
		}
	}
	return nil
}

// suggestionsFor is what codeforge recommends for one role with every other role as it is: the best available
// candidates that keep the reviewers independent of the coder. The provider order is not applied, so a model only
// another connected provider serves is still suggested, by its full ID.
func suggestionsFor(catalog []string, cfg config.Config, key string) []string {
	others := config.Clone(cfg)
	config.AssignRole(&others, key, nil)
	return recommendKeeping(catalog, others)[key]
}

// setRoleOptions are the roles to pick from: what each has now and what is suggested for it.
func setRoleOptions(cfg config.Config, rec map[string][]string) []forms.Option {
	var options []forms.Option
	for _, role := range roleFields {
		now := strings.Join(config.Current(cfg, role.key), ", ")
		detail := now
		if s := strings.Join(rec[role.key], ", "); s != "" && !sameModels(rec[role.key], config.Current(cfg, role.key)) {
			detail += " · suggested: " + s
		}
		options = append(options, forms.Option{Label: role.key, Detail: detail, Value: role.key, Group: role.title})
	}
	return options
}

// suggestFirst puts the suggested models at the top of a role's picker, marked, so Enter takes one.
func suggestFirst(field forms.Field, suggested []string) forms.Field {
	var top, rest []forms.Option
	for _, o := range field.Options {
		if slicesContainsModel(suggested, o.Value) {
			o.Label += "  (suggested)"
			o.Group = "Suggested"
			top = append(top, o)
			continue
		}
		rest = append(rest, o)
	}
	field.Options = slices.Concat(top, rest)
	if !field.Multi && field.Value == "" && len(top) > 0 {
		field.Value = top[0].Value
	}
	return field
}

// sameModels reports whether two lists name the same models, however each is written.
func sameModels(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, m := range a {
		if !slicesContainsModel(b, m) {
			return false
		}
	}
	return true
}

func slicesContainsModel(list []string, id string) bool {
	for _, m := range list {
		if m == id || config.ModelReferenceKey(config.ModelName(m)) == config.ModelReferenceKey(config.ModelName(id)) {
			return true
		}
	}
	return false
}

// runModelsSetInteractive asks for what codeforge models set was not given: the role, with what each has now and
// what is suggested, then its model, suggestions first. A choice that cannot be saved is said and asked again; Esc
// leaves without writing.
func runModelsSetInteractive(ctx context.Context, home, bin string, cfg config.Config, args []string) error {
	if len(args) > 0 {
		if _, ok := findRoleField(args[0]); !ok {
			return fmt.Errorf("%w %q; roles: %s", config.ErrUnknownRole, args[0], config.RoleKeys())
		}
	}
	fmt.Fprintln(os.Stderr, "codeforge: loading the connected-provider model catalog...")
	catalog, err := setCatalog(ctx, bin)
	if err != nil {
		return err
	}
	if len(catalog) == 0 {
		return config.ErrNoModels
	}
	contexts := setContexts(ctx, bin)
	rec := map[string][]string{}
	for _, role := range roleFields {
		rec[role.key] = suggestionsFor(catalog, cfg, role.key)
	}
	key := ""
	if len(args) > 0 {
		key = args[0]
	}
	note := ""
	for {
		if key == "" {
			description := "Pick a role to change. Esc leaves without saving."
			if note != "" {
				description = "Not saved: " + note
			}
			picked, err := setAsk("models set", forms.Field{Kind: forms.Search, Title: "Which model role?", Description: description,
				Header: "Role\tNow · suggested", Options: setRoleOptions(cfg, rec)})
			if err != nil {
				return leaveSet(err)
			}
			key = picked.Value
		}
		role, ok := findRoleField(key)
		if !ok {
			return fmt.Errorf("%w %q; roles: %s", config.ErrUnknownRole, key, config.RoleKeys())
		}
		field := suggestFirst(modelField(role, cfg, catalog, contexts), rec[key])
		if note != "" {
			field.Description = "Not saved: " + note + "  " + field.Description
		}
		answer, err := setAsk(role.title, field)
		if err != nil {
			return leaveSet(err)
		}
		models := answer.Values
		if !role.multi {
			models = []string{answer.Value}
		}
		next := config.Clone(cfg)
		if err := config.Apply(&next, key, models); err != nil {
			note = err.Error()
			continue
		}
		if err := validateSet(next); err != nil {
			note = err.Error() // the same role again, with why
			continue
		}
		if err := config.WriteFile(home, next); err != nil {
			return err
		}
		fmt.Printf("%s = %s\nWrote global %s\n", key, strings.Join(models, ", "), filepath.Join(config.Dir(home), "config.yaml"))
		return nil
	}
}

func findRoleField(key string) (roleField, bool) {
	for _, r := range roleFields {
		if r.key == key {
			return r, true
		}
	}
	return roleField{}, false
}

// leaveSet turns leaving the picker into a plain "nothing changed".
func leaveSet(err error) error {
	if errors.Is(err, forms.ErrAborted) {
		fmt.Fprintln(os.Stderr, "codeforge: nothing changed.")
		return nil
	}
	return err
}
