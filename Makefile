# codeforge is two programs: the CLI and codeforge-forms, which asks the questions at the terminal and must sit next to
# it. Install both with `make install`; `go install .` alone leaves every menu and prompt without its helper.
.PHONY: install test lint cover vuln check eval-stability release-check
install:
	go install . ./cmd/codeforge-forms

test:
	go test -race ./...

lint:
	golangci-lint run ./...
	go vet -tags eval ./...

cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...

# What CI runs on every pull request.
check: lint test vuln

# Measures how steady the gate is with today's review prompts, on real models (about 10 minutes, and it costs money), and
# records it in src/review/testdata/stability.json. It fails when the gate got less steady. Run it from a terminal after
# changing a review prompt, and commit the file: a release refuses prompts that were not measured.
EVAL_MODEL ?= subscriptions/claude-sonnet-5-6
EVAL_JURORS ?= deepseek/deepseek-v4-pro
eval-stability:
	CODEFORGE_EVAL_MODEL=$(EVAL_MODEL) CODEFORGE_EVAL_JURORS=$(EVAL_JURORS) CODEFORGE_EVAL_MODEL_LIMITS=deepseek/deepseek-v4-pro=4m30s \
	CODEFORGE_EVAL_RUNS=4 CODEFORGE_EVAL_CASES=commit-gate,ticket-plan,protect-sessions,provider-chains CODEFORGE_EVAL_RECORD=testdata/stability.json \
	go test -count=1 -tags eval ./src/review -run 'TestEvalLargeStability$$' -v -timeout 120m

# Run before tagging: the check a release makes on the review prompts.
release-check:
	CODEFORGE_RELEASE_CHECK=1 go test -count=1 ./src/review -run TestStabilityIsMeasured
