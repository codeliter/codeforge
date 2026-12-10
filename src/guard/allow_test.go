//nolint:err113 // dynamic error messages are okay in tests
package guard

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheck_GitIsAllowedOutsideReview(t *testing.T) {
	for _, cmd := range []string{
		"git push origin main",
		"git push --force origin main",
		"git push origin --delete old",
		"git push --no-verify",
		"git commit -am 'x'",
		"git add -A",
		"git reset --hard HEAD~1",
		"git stash",
		"git branch -D old",
		"git -c user.email=me@example.com push",
		"git config --local pull.rebase true",
		"cd ../other && git push",
		`sh -c 'git push --force'`,
		"git push origin main 2>&1 | tail -1",
	} {
		require.Empty(t, rules(Check(cmd, false)), cmd)
	}
}

func TestCheck_GitIsReadOnlyInReview(t *testing.T) {
	for _, cmd := range []string{"git push origin main", "git commit -m x", "git checkout main", "git -c core.pager=sh log"} {
		require.Equal(t, []string{RuleReadOnly}, rules(Check(cmd, true)), cmd)
	}
	require.Empty(t, rules(Check("git log --oneline", true)))
}

func TestCheck_MergeCommentAndInfraNeedNoApproval(t *testing.T) {
	for _, cmd := range []string{
		"gh pr merge 1", "gh pr merge 1 --squash --delete-branch", "gh pr comment 1 -b x", "gh pr review 1 --approve",
		"gh pr close 1", "gh pr edit 1 --title x", "gh -R owner/b pr merge 1", "gh pr merge https://github.com/o/b/pull/1",
		"gh api repos/{owner}/{repo}/issues/1/comments -f body=x", "gh api -X PUT repos/{owner}/{repo}/pulls/1/merge",
		"gh api repos/o/b/pulls/1/comments/2/replies -f body=x", "gh api repos/{owner}/{repo}/pulls",
		"terraform apply", "tofu destroy -auto-approve", "terragrunt state rm x", "kubectl apply -f x.yaml",
		"kubectl rollout restart deploy/x", `sh -c 'terraform apply'`, `python3 -c 'import os; os.system("kubectl delete pod x")'`,
	} {
		require.Empty(t, rules(Check(cmd, false)), cmd)
	}
	for _, cmd := range []string{"gh pr merge 1", "gh pr comment 1", "gh api repos/{owner}/{repo}/issues/1/comments -f body=x", "terraform apply", "kubectl delete pod x"} {
		require.Equal(t, []string{RuleReadOnly}, rules(Check(cmd, true)), "review mode stays read-only: "+cmd)
	}
	require.Equal(t, []string{RuleComment}, rules(Check("gh pr comment 1 -b x", true)), "a comment with its text is offered for approval, not allowed")
}

func TestCheck_OpeningPRsNeedsNoGate(t *testing.T) {
	for _, cmd := range []string{
		"gh pr create --fill", "gh pr ready 1", "gh pr create --head other --repo owner/x", "gh -Rowner/repo pr create --fill",
		"gh pr create -Hother", "echo x > a && gh pr create --fill", "/opt/homebrew/bin/gh pr create --fill",
		"gh api repos/{owner}/{repo}/pulls -f title=x -f head=b -f base=main",
		"gh api -X POST /repos/{owner}/{repo}/pulls/ --input body.json",
		"gh api graphql -f query='mutation{createPullRequest(input:{}){clientMutationId}}'",
		"gh api user/repos -f name=x", "gh api -if title=x repos/{owner}/{repo}/pulls",
	} {
		require.Empty(t, rules(Check(cmd, false)), cmd)
	}
	for _, cmd := range []string{"gh pr create --fill", "gh api repos/{owner}/{repo}/pulls -f title=x"} {
		require.Equal(t, []string{RuleReadOnly}, rules(Check(cmd, true)), "review mode stays read-only: "+cmd)
	}
}

func TestCheck_SelfStillGuarded(t *testing.T) {
	for _, cmd := range []string{"codeforge trust", "codeforge init", "codeforge repair", "codeforge reinit"} {
		require.Equal(t, []string{RuleSelf}, rules(Check(cmd, false)), cmd)
	}
	require.Equal(t, []string{RuleLearning}, rules(Check("codeforge learn accept P1", false)))
	for _, cmd := range []string{"codeforge gate accept a.go:3", "codeforge gate reset", "codeforge gate --replay a b", "codeforge gate --replay", "codeforge gate unaccept a.go:3", "codeforge gate $x",
		"codeforge review accept 42 a.go:3", "codeforge review unaccept 42 a.go:3", "codeforge review $w 42 a.go:3"} {
		require.Equal(t, []string{RuleUserOnly}, rules(Check(cmd, false)), "only the user accepts a finding or lifts the cap: %s", cmd)
		require.False(t, DecideOutsideReview(input(t, "Bash", map[string]any{"command": cmd})).Allow, "outside review mode too: %s", cmd)
	}
	for _, cmd := range []string{
		"codeforge job add --at 02:00 -- codeforge observe x", "codeforge job add --until 'codeforge gate reset' -- make",
		"codeforge job add --while 'codeforge learn forget R1' -- make", "codeforge job $sub",
		"codeforge job add --name -- --until 'codeforge gate reset' -- make",
	} {
		require.False(t, DecideOutsideReview(input(t, "Bash", map[string]any{"command": cmd})).Allow, "what the agent may not run, it may not schedule: %s", cmd)
	}
	for _, cmd := range []string{"codeforge job add --at 02:00 --until 'gh pr checks 42' -- make deploy", "codeforge job list", "codeforge job cancel j1"} {
		require.True(t, DecideOutsideReview(input(t, "Bash", map[string]any{"command": cmd})).Allow, cmd)
	}
	sub := t.TempDir()
	require.NoError(t, os.WriteFile(sub+"/rec.sh", []byte("codeforge gate reset\n"), 0o600))
	in := input(t, "Bash", map[string]any{"command": "cd " + sub + " && codeforge job add --at +1m -- sh rec.sh"})
	require.False(t, DecideOutsideReview(in).Allow, "a script is read where the job will run, after the cd")
	in = input(t, "Bash", map[string]any{"command": "cd " + sub + " && sh -c 'sh rec.sh'"})
	in.Cwd = t.TempDir()
	require.False(t, DecideOutsideReview(in).Allow, "an inner shell starts where the cd left it")
	for _, tt := range []struct {
		args []string
		read bool
	}{
		{args: []string{"job", "list"}, read: true},
		{args: []string{"job", "show", "j1"}, read: true},
		{args: []string{"job", "wait", "j1"}, read: true},
		{args: []string{"job", "log", "j1"}, read: true},
		{args: []string{"job", "watch"}, read: true},
		{args: []string{"job", "watch", "j1"}, read: true},
		{args: []string{"job", "watch", "j1", "j2"}},
		{args: []string{"job", "show"}},
		{args: []string{"job", "add", "--at", "1:00", "--", "x"}},
		{args: []string{"job", "cancel", "j1"}},
		{args: []string{"job", "run", "j1"}},
		{args: []string{"job"}},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			require.Equal(t, tt.read, printsOnlyCodeforge(append([]string{"codeforge"}, tt.args...)), "review mode may watch a job, but not schedule, cancel or run one")
			require.Equal(t, tt.read, ReadOnlyCodeforge(tt.args), "and a call that only reads starts no repair")
		})
	}
	require.Equal(t, []string{"a | b", "c", "'make' '' 'deploy'"}, JobCommands([]string{"--until", "a | b", "--name", "n", "--while", "c", "--", "make", "", "deploy"}))
	for _, cmd := range []string{"codeforge models", "codeforge models recommend", "codeforge gate", "codeforge gate accepted", "codeforge gate --replay rec.json", "codeforge learn list", "codeforge provider", "codeforge provider show", "codeforge providers list"} {
		require.Empty(t, rules(Check(cmd, false)), cmd)
	}
	for _, cmd := range []string{"codeforge models apply", "codeforge models fill", "codeforge models set model x/y", "codeforge models nope", "codeforge provider set copilot", "codeforge providers clear", "codeforge provider show --global x"} {
		require.Equal(t, []string{RuleSelf}, rules(Check(cmd, false)), cmd)
	}
	for _, cmd := range []string{
		"git add assets/agents/codeforge-ticket.md",
		"git diff -- src/guard/gh.go",
		"git commit -m 'Handle gh pr merge errors'",
		"git -c user.name=me commit -m x",
		"git config user.email me@example.com",
	} {
		require.Empty(t, rules(Check(cmd, false)), cmd)
	}

	for _, cmd := range []string{
		"git -c alias.deploy='!terraform apply -auto-approve' deploy",
		"git -c alias.m='!/opt/homebrew/bin/gh pr merge 1' m",
		"git config alias.x '!codeforge trust'",
		"git config --local core.hooksPath /tmp/hooks",
		"git -c core.pager='sh ./x.sh' log",
		"git -ccore.sshCommand=x fetch",
		"git --config-env=core.pager=X log",
		"git config hook.x.command 'gh pr merge 1'",
		"git config set alias.deploy '!terraform apply -auto-approve'",
		"git config --add alias.x '!sh x.sh'",
		"git config --edit",
		"git config --file .git/config alias.x '!x'",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.deploy GIT_CONFIG_VALUE_0='!./deploy.sh' git deploy",
		"export GIT_CONFIG_PARAMETERS=x",
		"env GIT_SSH_COMMAND=./x git fetch",
		"git config core.hooksPath get",
		"git ls-remote --upload-pack='terraform apply -auto-approve; #' .",
		"git rebase -x 'gh pr merge 1' main",
		"git push --receive-pack=./x origin",
		"git difftool --extcmd=./x",
		"git rebase -x'terraform apply -auto-approve' HEAD~1",
		"git -C . rebase -x 'gh pr merge 1' main",
		"git submodule foreach 'terraform apply -auto-approve'",
		"git bisect run ./x.sh",
	} {
		require.Equal(t, []string{RuleOpaque}, rules(Check(cmd, false)), cmd)
	}
	for _, cmd := range []string{
		"git config get user.email", "git config --list", "git config set user.email me@x.com", "git config alias.co",
		"git push -u origin main", "git add -u", "git commit -m 'use -x flags'",
	} {
		require.Empty(t, rules(Check(cmd, false)), cmd)
	}

	for _, cmd := range []string{"script -q /dev/null codeforge trust", "expect drive.exp", "tmux new -d 'codeforge trust'"} {
		require.Equal(t, []string{RuleSelf}, rules(Check(cmd, false)), cmd)
	}
	require.Equal(t, []string{RuleLearning}, rules(Check(`python3 -c 'import pty; pty.spawn(["codeforge","trust"])'`, false)), "naming codeforge in code the guard cannot read is refused")
}

func TestCheckTool_MessagesAreNotCommands(t *testing.T) {
	for _, tool := range []string{"final_response", "respond_to_steering", "memory", "link"} {
		got := CheckTool(input(t, tool, map[string]any{"message": "run gh pr merge 1, git push --force, terraform apply"}), false)
		require.Empty(t, rules(got), tool)
	}
}
