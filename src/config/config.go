package config

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"maps"
	"slices"

	"github.com/codeliter/codeforge/src/effort"
	"github.com/codeliter/codeforge/src/review"
)

var (
	ErrSecondOpinionIsReviewer = errors.New("review.second_opinion must differ from review.model")
	ErrReviewerIsCoder         = errors.New("review.model must differ from model, the model that writes the code")
	ErrLightIsCoder            = errors.New("review.light_model must differ from model, the model that writes the code")
	ErrSecondOpinionIsCoder    = errors.New("review.second_opinion must not include model, the model that writes the code")
	ErrDuplicateModels         = errors.New("model IDs must be unique within each role")
	ErrSensitivePath           = errors.New("review.sensitive_paths holds an unusable pattern")
	ErrCheckPath               = errors.New("check_paths holds an unusable pattern")
	ErrReviewTimeLimit         = errors.New("review.time_limit must be a duration from 1m to 4m30s")
)

type Config struct {
	Model       string            `json:"model,omitempty" yaml:"model,omitempty"`
	Expert      string            `json:"expert,omitempty" yaml:"expert,omitempty"`
	Judges      []string          `json:"judges,omitempty" yaml:"judges,omitempty"`
	Review      ReviewConfig      `json:"review,omitzero" yaml:"review,omitempty"`
	Init        string            `json:"init,omitempty" yaml:"init,omitempty"`
	DefaultMode string            `json:"default_mode,omitempty" yaml:"default_mode,omitempty"` //nolint:tagliatelle // Preserve the established configuration keys.
	Routing     map[string]string `json:"routing,omitempty" yaml:"routing,omitempty"`
	Providers   *ProviderPolicy   `json:"providers,omitempty" yaml:"providers,omitempty"`
	// CheckPaths are the files that decide whether a change passes, such as acceptance tests or a check script, in the
	// patterns review.sensitive_paths takes. The agent asks before it changes one, and the gate reviews a change to one at
	// the risky tier. DefaultCheckPaths always count; a project can add paths but never remove any.
	CheckPaths []string `json:"check_paths,omitempty" yaml:"check_paths,omitempty"` //nolint:tagliatelle // Configuration keys are snake case.
	// WorkSandbox set to false runs the shell commands of work, ticket and chat sessions outside codeforge's sandbox.
	// Only the global file can turn it off: Merge never copies it from a project, so a checkout cannot loosen it.
	WorkSandbox *bool `json:"work_sandbox,omitempty" yaml:"work_sandbox,omitempty"` //nolint:tagliatelle // Configuration keys are snake case.
}

// WorkSandboxOn reports whether the commands of work, ticket and chat sessions run in codeforge's sandbox; on unless
// the global configuration turns it off.
func (cfg Config) WorkSandboxOn() bool { return cfg.WorkSandbox == nil || *cfg.WorkSandbox }

type ReviewConfig struct {
	Model         string   `json:"model,omitempty" yaml:"model,omitempty"`
	SecondOpinion []string `json:"second_opinion,omitempty" yaml:"second_opinion,omitempty"` //nolint:tagliatelle // Preserve the established configuration keys.
	// Light reviews docs-only changes; code changes always use Model. Empty means the normal reviewer.
	Light string `json:"light_model,omitempty" yaml:"light_model,omitempty"` //nolint:tagliatelle // Preserve the established configuration keys.
	// SensitivePaths are paths the repository's owners always want reviewed at the risky tier, whatever the judges say:
	// "auth/" (any directory of that name), "src/guard/*.go" (a path) or "*.sql" (a file name). They only add scrutiny.
	SensitivePaths []string `json:"sensitive_paths,omitempty" yaml:"sensitive_paths,omitempty"` //nolint:tagliatelle // Preserve the established configuration keys.
	// TimeLimit is the longest one reviewer or juror runs, as a Go duration ("4m"): longer lets a slow model finish a
	// large change. Empty is review.DefaultAgentLimit; it is never more than MaxReviewTimeLimit.
	TimeLimit string `json:"time_limit,omitempty" yaml:"time_limit,omitempty"` //nolint:tagliatelle // Configuration keys are snake case.
	// TimeLimits gives named reviewer models a limit of their own, within the same bounds as TimeLimit: a slow
	// second opinion can run to 4m30s while the others keep TimeLimit. Keyed by the model as configured.
	TimeLimits map[string]string `json:"time_limits,omitempty" yaml:"time_limits,omitempty"` //nolint:tagliatelle // Configuration keys are snake case.
}

// The bounds of review.time_limit: below the least a reviewer needs to start and read a change, or above what keeps a
// review short enough to wait for, it is refused.
const (
	MinReviewTimeLimit = time.Minute
	MaxReviewTimeLimit = 4*time.Minute + 30*time.Second
)

// ReviewTimeLimit is the configured reviewer time limit, 0 when none is set.
func (r ReviewConfig) ReviewTimeLimit() (time.Duration, error) {
	if r.TimeLimit == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(r.TimeLimit)
	if err != nil {
		return 0, fmt.Errorf("%w: %q is no duration such as 4m or 3m30s", ErrReviewTimeLimit, r.TimeLimit)
	}
	if d < MinReviewTimeLimit || d > MaxReviewTimeLimit {
		return 0, fmt.Errorf("%w: %s is outside %s to %s", ErrReviewTimeLimit, d, MinReviewTimeLimit, MaxReviewTimeLimit)
	}
	return d, nil
}

// ModelTimeLimits is review.time_limits parsed: each named model's own reviewer time limit.
func (r ReviewConfig) ModelTimeLimits() (map[string]time.Duration, error) {
	out := make(map[string]time.Duration, len(r.TimeLimits))
	for model, limit := range r.TimeLimits {
		if !ValidModelReference(model) {
			return nil, fmt.Errorf("%w: %q is no model reference", ErrReviewTimeLimit, model)
		}
		d, err := ReviewConfig{TimeLimit: limit}.ReviewTimeLimit()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", model, err)
		}
		if d > 0 {
			out[model] = d
		}
	}
	return out, nil
}

// The defaults are what runs when nothing was saved, with no look at what the provider serves, so they stay on models
// every Copilot plan has: Opus 5.6 is missing from some plans and off until an admin allows it in others. Setup saves the
// first candidate of each role (see Roles) that the connected providers do serve.
const (
	DefaultModel       = "copilot/claude-opus-5.5"
	DefaultExpertModel = "copilot/claude-fable-5.2"
	DefaultReviewModel = "copilot/gpt-6.1-sol"
	DefaultLightModel  = "copilot/deepseek-v4.1-flash"
	// DefaultInitModel writes the persona; drafting needs no more than Sonnet.
	DefaultInitModel = "copilot/claude-sonnet-5.5"
)

var DefaultSecondOpinion = []string{"copilot/kimi-k3"}

// DefaultCheckPaths are the files that decide what passes in every repository: CI and who must approve a change.
var DefaultCheckPaths = []string{".github/workflows/", ".github/CODEOWNERS", "CODEOWNERS"}

// RiskyPaths are the paths whose change always gets the risky review tier: the sensitive paths and every check path.
// The gate and codeforge review both size a change with it, so the same change gets the same tier from either.
func RiskyPaths(cfg Config) []string {
	return append(slices.Clone(cfg.Review.SensitivePaths), CheckPatterns(cfg)...)
}

// CheckPatterns is every check path in force: the defaults and the configured ones.
func CheckPatterns(cfg Config) []string {
	out := slices.Clone(DefaultCheckPaths)
	for _, p := range cfg.CheckPaths {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func Dir(home string) string {
	return filepath.Join(home, ".codeforge")
}

// LoadGlobal retains the global-only contract for setup and existing callers.
func LoadGlobal(home string) (Config, error) {
	return Load(home, "", nil)
}

// Load applies project overrides before environment overrides and defaults.
func Load(home, project string, ask Approver) (Config, error) {
	cfg, err := ReadFile(home)
	if err != nil {
		return cfg, err
	}
	if project != "" && !SameScope(home, project) {
		local, err := ReadTrustedProject(home, project, ask)
		if err != nil {
			return cfg, err
		}
		cfg = Merge(cfg, local)
	}
	cfg = Environment(cfg)
	cfg = Defaults(cfg)
	return cfg, Validate(cfg)
}
func LoadBase(home string) (Config, error) {
	cfg, err := ReadFile(home)
	if err != nil {
		return cfg, err
	}
	cfg = Defaults(cfg)
	return cfg, nil
}

// EnvironmentNames are the variables Environment reads, for whatever must run without a caller's overrides.
var EnvironmentNames = []string{
	"CODEFORGE_MODEL", "CODEFORGE_INIT", "CODEFORGE_EXPERT", "CODEFORGE_MODE", "CODEFORGE_REVIEW_MODEL",
	"CODEFORGE_REVIEW_LIGHT_MODEL", "CODEFORGE_REVIEW_TIME_LIMIT", "CODEFORGE_JUDGES", "CODEFORGE_REVIEW_SECOND_OPINION",
}

// Environment applies the one-off overrides named in EnvironmentNames on top of cfg.
func Environment(cfg Config) Config {
	OverrideEnv(&cfg.Model, "CODEFORGE_MODEL")
	OverrideEnv(&cfg.Init, "CODEFORGE_INIT")
	OverrideEnv(&cfg.Expert, "CODEFORGE_EXPERT")
	OverrideEnv(&cfg.DefaultMode, "CODEFORGE_MODE")
	OverrideEnv(&cfg.Review.Model, "CODEFORGE_REVIEW_MODEL")
	OverrideEnv(&cfg.Review.Light, "CODEFORGE_REVIEW_LIGHT_MODEL")
	OverrideEnv(&cfg.Review.TimeLimit, "CODEFORGE_REVIEW_TIME_LIMIT")
	overrideList(&cfg.Judges, "CODEFORGE_JUDGES")
	overrideList(&cfg.Review.SecondOpinion, "CODEFORGE_REVIEW_SECOND_OPINION")
	return cfg
}

func Defaults(cfg Config) Config {
	choice := func(id string) string {
		if cfg.Providers != nil && cfg.Providers.Primary != "" {
			return ModelName(id)
		}
		return id
	}
	if cfg.Init == "" && cfg.Model == "" {
		cfg.Init = choice(DefaultInitModel)
	}
	cfg.Model = cmp.Or(cfg.Model, choice(DefaultModel))
	cfg.Init = cmp.Or(cfg.Init, cfg.Model)
	cfg.Expert = cmp.Or(cfg.Expert, choice(DefaultExpertModel))
	cfg.Review.Model = cmp.Or(cfg.Review.Model, choice(DefaultReviewModel))
	cfg.Review.Light = cmp.Or(cfg.Review.Light, choice(DefaultLightModel))
	if len(cfg.Judges) == 0 {
		cfg.Judges = nil
		for _, id := range effort.DefaultJudges {
			cfg.Judges = append(cfg.Judges, choice(id))
		}
	}
	if len(cfg.Review.SecondOpinion) == 0 {
		cfg.Review.SecondOpinion = nil
		for _, id := range DefaultSecondOpinion {
			cfg.Review.SecondOpinion = append(cfg.Review.SecondOpinion, choice(id))
		}
	}
	return cfg
}

func Validate(cfg Config) error {
	if err := ValidateProviderPolicy(cfg.Providers); err != nil {
		return err
	}
	if err := ValidMode(cfg.DefaultMode); err != nil {
		return err
	}
	if cfg.Model != "" && cfg.Review.Model == cfg.Model {
		return fmt.Errorf("%w (%s)", ErrReviewerIsCoder, cfg.Model)
	}
	if cfg.Model != "" && cfg.Review.Light == cfg.Model {
		return fmt.Errorf("%w (%s)", ErrLightIsCoder, cfg.Model)
	}
	if _, err := cfg.Review.ReviewTimeLimit(); err != nil {
		return err
	}
	if _, err := cfg.Review.ModelTimeLimits(); err != nil {
		return err
	}
	for _, p := range cfg.Review.SensitivePaths {
		if why := review.ValidSensitivePattern(p); why != "" {
			return fmt.Errorf("%w: %q %s", ErrSensitivePath, p, why)
		}
	}
	for _, p := range cfg.CheckPaths {
		if why := review.ValidSensitivePattern(p); why != "" {
			return fmt.Errorf("%w: %q %s", ErrCheckPath, p, why)
		}
	}
	for _, m := range cfg.Review.SecondOpinion {
		if m == cfg.Review.Model {
			return fmt.Errorf("%w (%s)", ErrSecondOpinionIsReviewer, m)
		}
		if m == cfg.Model {
			return fmt.Errorf("%w (%s)", ErrSecondOpinionIsCoder, m)
		}
	}
	for _, role := range Roles {
		seen := make(map[string]bool)
		for _, model := range Current(cfg, role.Key) {
			if seen[model] {
				return fmt.Errorf("%w: %s", ErrDuplicateModels, role.Key)
			}
			seen[model] = true
			if !ValidModelReference(model) {
				return fmt.Errorf("%w for %s: %q", ErrNotProviderModel, role.Key, model)
			}
		}
	}
	return validateRouting(cfg.Routing)
}

func ReadFile(home string) (Config, error) {
	return readConfigDirectory(Dir(home), true)
}

func WriteFile(home string, cfg Config) error {
	return WriteYAML(Dir(home), cfg)
}

func OverrideEnv(dst *string, env string) {
	if v := os.Getenv(env); v != "" {
		*dst = v
	}
}

func overrideList(dst *[]string, env string) {
	if v := os.Getenv(env); v != "" {
		*dst = SplitList(v)
	}
}

func SplitList(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Clone copies cfg deeply, so that editing the copy leaves cfg alone.
func Clone(cfg Config) Config {
	cfg.Providers = cfg.Providers.Clone()
	cfg.Judges = slices.Clone(cfg.Judges)
	cfg.Review.SecondOpinion = slices.Clone(cfg.Review.SecondOpinion)
	cfg.Review.SensitivePaths = slices.Clone(cfg.Review.SensitivePaths)
	cfg.CheckPaths = slices.Clone(cfg.CheckPaths)
	cfg.Routing = maps.Clone(cfg.Routing)
	return cfg
}
