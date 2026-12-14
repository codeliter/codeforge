package review

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"time"
)

// Resolutions remembers which model really answered for each model name a gate asked for, as the engine last reported
// it (Empryo 4 and later). A provider can move a name to a newer snapshot; with the resolution in the verdict cache's
// key, verdicts from the old snapshot stop matching once a fresh call has seen the new one.
type Resolutions struct {
	Dir string
}

const resolutionsFile = "resolved-models.json"

// Load returns the remembered resolutions; none when the file is missing, unreadable or older than cacheTTL.
func (r Resolutions) Load(now time.Time) map[string]string {
	var saved struct {
		At     time.Time         `json:"at"`
		Models map[string]string `json:"models"`
	}
	data, err := os.ReadFile(filepath.Join(r.Dir, resolutionsFile))
	if err != nil || json.Unmarshal(data, &saved) != nil || now.Sub(saved.At) > cacheTTL {
		return map[string]string{}
	}
	return saved.Models
}

// Save merges seen into the remembered resolutions. A failure only costs a fresh call next time.
func (r Resolutions) Save(seen map[string]string, now time.Time) {
	if len(seen) == 0 {
		return
	}
	models := r.Load(now)
	maps.Copy(models, seen)
	_ = writeJSON(r.Dir, filepath.Join(r.Dir, resolutionsFile), "model resolutions", struct { //nolint:errcheck // see above
		At     time.Time         `json:"at"`
		Models map[string]string `json:"models"`
	}{now, models})
}
