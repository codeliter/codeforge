package guard

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOnlyCommits_RefusesWhatRewritesHistory(t *testing.T) {
	for _, c := range []string{
		"git commit -m fix", "git add -A && git commit -m fix", "git tag", "git tag -l 'v*'", "git branch",
		"git branch topic", "git checkout main", "git switch -c topic", "git status", "git branch -vv",
		"git tag -n1", "git tag -l v1", "git branch --list", "git tag --sort refname", "git tag --format '%(refname)' --merged main",
	} {
		require.True(t, OnlyCommits(shellCall(t, "shell", c)), c)
	}
	for _, c := range []string{
		"git reset --hard HEAD~1", "git reset HEAD~1", "git tag -f v1", "git tag v1", "git tag -d v1",
		"git checkout -B other", "git switch -C other", "git branch -f main HEAD~1", "git branch -D topic",
		"git commit --amend --no-edit", "git update-ref refs/heads/main HEAD~1", "git -C . reset --hard",
		"git pull", "git push", "git branch -vD topic", "git branch -fu x", "git tag -n -f v1 HEAD~1",
		"git tag --sort=x -d v1", "git tag -am msg v2", "git checkout -fB x",
	} {
		require.False(t, OnlyCommits(shellCall(t, "shell", c)), c)
	}
}

func TestPosts_ATypedFieldIsNoFileRead(t *testing.T) {
	tests := map[string]bool{
		"gh api graphql -F owner=x -f query='query{viewer{login}}'":    false,
		"gh api graphql -F owner=x -F n=3 -f query='query{a}'":         false,
		"gh api graphql -F query=@q.graphql":                           true,
		"gh api graphql --field=query=@q.graphql":                      true,
		"gh api graphql -Fquery=@q.graphql":                            true,
		"gh api graphql --input q.json":                                true,
		"gh api graphql -f query='mutation{addComment(input:{}){id}}'": true,
	}
	for c, want := range tests {
		require.Equal(t, want, Posts(shellCall(t, "shell", c)) > 0, c)
	}
}

func TestEdits_ReadsAndWritesOfFormattersAndArchives(t *testing.T) {
	tests := map[string]bool{
		"black a.py": true, "black --check a.py": false, "black --diff a.py": false,
		"ruff format .": true, "ruff format --check .": false, "ruff check .": false, "ruff check --fix .": true,
		"tar tf a.tar": false, "tar -tvf a.tar": false, "tar --list -f a.tar": false,
		"tar xf a.tar": true, "tar -czf a.tgz src": true, "tar --extract -f a.tar": true,
		"unzip -l a.zip": false, "unzip -qql a.zip": false, "unzip a.zip": true, "unzip -o a.zip": true,
		"unzip a.zip -d -tmpl": true, "unzip a.zip -x -lp": true, "unzip a.zip -dout": true, "unzip -z a.zip": false,
		"sed -i s/a/b/ a.go": true, "sed -ni s/a/b/p a.go": true, "sed -i.bak s/a/b/ a.go": true,
		"sed --in-place=.bak s/a/b/ a.go": true, "sed -n s/a/b/p a.go": false, "sed -e s/i/j/ a.go": false,
		"perl -pi -e s/a/b/ a.go": true, "perl -i.bak -pe s/a/b/ a.go": true, "perl -ne print a.go": false,
		"perl -MList::Util -e 1": false, "perl -0pi -e s/a/b/ a.go": true, "perl -0777pi -e s/a/b/ a.go": true,
		"perl -lpi -e s/a/b/ a.go": true, "black --version": false, "black --help": false,
	}
	for c, want := range tests {
		require.Equal(t, want, Edits(shellCall(t, "shell", c)), c)
	}
}

func TestCheck_ALearningNameCarriedIntoAShellIsRefused(t *testing.T) {
	for _, c := range []string{
		"c=codeforge; d=learn; export c d; bash -c '$c $d correct x'",
		"c=codeforge bash -c '$c observe x'",
	} {
		require.Contains(t, rules(Check(c, false)), RuleLearning, c)
	}
	require.Empty(t, rules(Check("x=1; bash -c 'echo $x'", false)), "no codeforge in the line, nothing to refuse")
}

func TestCheckReadOnlyTool_AnEditThroughRunToolIsRefused(t *testing.T) {
	args, err := json.Marshal(map[string]any{"name": "edit_file", "args": map[string]any{"path": "a.go"}})
	require.NoError(t, err)
	require.NotEmpty(t, checkReadOnlyTool(Input{Tool: "run_tool", Args: args}))
}
