package review

import (
	"os"
	"path/filepath"
	"sync"
)

// verdictSchema is the JSON Schema of the verdict block (see VerdictInstructions). Given with --response-schema, it
// makes a malformed verdict, and the retry it costs, much rarer: each retry is another random answer. Empryo 4 shapes
// the answer by it; an older engine ignores the flag with a warning and the verdict is read from the text as before.
const verdictSchema = `{
  "type": "object",
  "properties": {
    "verdict": {"type": "string", "enum": ["pass", "fail"]},
    "summary": {"type": "string"},
    "blocking": {"type": "array", "items": {"$ref": "#/$defs/finding"}},
    "should": {"type": "array", "items": {"$ref": "#/$defs/finding"}}
  },
  "required": ["verdict", "summary", "blocking", "should"],
  "additionalProperties": false,
  "$defs": {
    "finding": {
      "type": "object",
      "properties": {
        "file": {"type": "string"},
        "line": {"type": "integer"},
        "what": {"type": "string"},
        "invariant": {"type": "string"}
      },
      "required": ["file", "line", "what"],
      "additionalProperties": false
    }
  }
}`

// verdictSchemaFile writes the schema once per process, outside the repository reviewers may not write, and returns its
// path; "" when it cannot be written, which only means no schema is sent.
var verdictSchemaFile = sync.OnceValue(func() string {
	p := filepath.Join(os.TempDir(), "codeforge-verdict-"+CacheKey(verdictSchema)[:12]+".json")
	if err := os.WriteFile(p, []byte(verdictSchema), cacheFilePerm); err != nil {
		return ""
	}
	return p
})
