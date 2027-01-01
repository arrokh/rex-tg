STATICCHECK := go run honnef.co/go/tools/cmd/staticcheck@v0.8.2
BIN := bin/rex-tg
INSTALL_DIR ?= $(HOME)/.local/bin
TEST_PARALLEL ?= 4

.PHONY: miniapp-js build test core check fmt install e2e speed-miniapp clean formula-release

build:
	go build -o $(BIN) ./cmd/rex-tg

test:
	go test ./...

# core runs one daemon test per core flow: pairing, listing and opening a
# topic, typing a message, the safety check, answers and progress, an alert,
# pi-vim and Claude Code vim, at-most-once sends, a restart, a stopped agent,
# and a deleted topic. It fails when a name here no longer matches a test.
CORE_TESTS := TestPairing TestAgentsListsPiPane TestOpenTopicWithIntroAndBackfill \
	TestMessageWaitsForIdleThenTypes TestRefusedWhenShellInFront TestProgressMessageBecomesSummary \
	TestPermissionAlert TestPiVimReachesInsertBeforeThePaste TestClaudeVisualModeIsLeftBeforeThePaste \
	TestUnknownReplyIsCheckedAndSentOnce TestFailedTypingIsNeverRetried TestRestartRecovery \
	TestPaneClosedClosesTopicAndKeepsHistory TestAgentDyingMidTurnEndsTheTurn TestDeletedTopicDetachesAutomaticallyFromAgents \
	TestNewStartsAnAgentAndOpensItsTopic TestFinalAnswerImageIsSentAfterTheAnswer
empty :=
space := $(empty) $(empty)
CORE_RUN := ^($(subst $(space),|,$(strip $(CORE_TESTS))))$$

core:
	@found=$$(go test -list '$(CORE_RUN)' ./internal/daemon/ | grep -c '^Test'); \
	if [ "$$found" -ne $(words $(CORE_TESTS)) ]; then \
		echo "make core: found $$found of $(words $(CORE_TESTS)) tests; fix CORE_TESTS in the Makefile"; exit 1; \
	fi
	go test -count=1 -run '$(CORE_RUN)' ./internal/daemon/

check:
	@test -z "$$(gofmt -l . | grep -v '^vendor/')" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	go vet ./...
	$(STATICCHECK) ./...
	# Bound test parallelism so race-instrumented subprocess fixtures keep their deadlines.
	go test -race -parallel=$(TEST_PARALLEL) ./...

fmt:
	gofmt -w .

install: build
	install -d $(INSTALL_DIR)
	install -m 0755 $(BIN) $(INSTALL_DIR)/rex-tg

e2e:
	go test -tags e2e -count=1 ./e2e/...

# miniapp-js makes app.min.js, which the phone loads, from app.js. Run it after
# each change of app.js (a test checks it). It needs Node.js and npm.
MINIAPP := internal/miniapp
ESBUILD := $(MINIAPP)/third_party/ui-sdk/node_modules/.bin/esbuild
miniapp-js:
	@test -x $(ESBUILD) || (cd $(MINIAPP)/third_party/ui-sdk && npm ci --no-audit --no-fund)
	@{ echo "// app.js $$(shasum -a 256 $(MINIAPP)/app.js | cut -d' ' -f1)"; \
	$(ESBUILD) $(MINIAPP)/app.js --minify --target=es2018 --charset=utf8 --legal-comments=none; } > $(MINIAPP)/app.min.js.new
	@mv $(MINIAPP)/app.min.js.new $(MINIAPP)/app.min.js

# speed-miniapp prints how long the Mini App takes on a slow phone (Chromium).
# Run it before and after a change. REX_TG_SPEED_* change it (e2e/speed_test.go).
speed-miniapp:
	REX_TG_SPEED=1 go test -tags e2e -count=1 -v -run TestMiniAppSpeed ./e2e | grep -vE "^ +e2e_test.go"

# formula-release prints the stable url lines of Formula/rex-tg.rb for a
# pushed tag (git tag and revision). Usage: make formula-release TAG=v0.1.0
formula-release:
	@scripts/formula-release.sh $(TAG)

clean:
	rm -rf bin
