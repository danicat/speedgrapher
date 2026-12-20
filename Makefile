# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Sane default for VERSION derived dynamically from Git tags
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//')
ifeq ($(VERSION),)
  VERSION := dev
endif
LDFLAGS = -ldflags "-s -w -X main.version=$(VERSION)"

BINARY_DIR = bin
BINARY_NAME = speedgrapher
BINARY = $(BINARY_DIR)/$(BINARY_NAME)
PLUGIN_DIR ?= $(HOME)/.gemini/config/plugins/speedgrapher

UI_DIR = internal/app/ui

ui:
	@if [ ! -d "$(UI_DIR)/node_modules" ]; then \
		cd $(UI_DIR) && npm ci; \
	fi
	cd $(UI_DIR) && npm run build

build: ui
	@mkdir -p $(BINARY_DIR)
	go build $(LDFLAGS) -o $(BINARY) ./cmd/speedgrapher
	go install $(LDFLAGS) ./cmd/speedgrapher

install-plugin: build
	@mkdir -p $(PLUGIN_DIR)
	@TMP_VOCAB=""; \
	if [ -f "$(PLUGIN_DIR)/styles/config/vocabularies/Speedgrapher/accept.txt" ]; then \
		TMP_VOCAB=$$(mktemp); \
		cp "$(PLUGIN_DIR)/styles/config/vocabularies/Speedgrapher/accept.txt" "$$TMP_VOCAB"; \
	fi; \
	TMP_VALE=""; \
	if [ -f "$(PLUGIN_DIR)/.vale.ini" ]; then \
		TMP_VALE=$$(mktemp); \
		cp "$(PLUGIN_DIR)/.vale.ini" "$$TMP_VALE"; \
	fi; \
	rsync -a --delete \
		--exclude='.git/' \
		--exclude='dist/' \
		--exclude='*/node_modules/' \
		--exclude='node_modules/' \
		--exclude='.gemini/' \
		--exclude='.godoctor/' \
		--exclude='coverage.out' \
		./ $(PLUGIN_DIR)/; \
	if [ -n "$$TMP_VOCAB" ] && [ -f "$$TMP_VOCAB" ]; then \
		awk 'NF && !seen[$$0]++' "$(PLUGIN_DIR)/styles/config/vocabularies/Speedgrapher/accept.txt" "$$TMP_VOCAB" > "$$TMP_VOCAB.merged" && \
		mv "$$TMP_VOCAB.merged" "$(PLUGIN_DIR)/styles/config/vocabularies/Speedgrapher/accept.txt"; \
		rm -f "$$TMP_VOCAB"; \
	fi; \
	if [ -n "$$TMP_VALE" ] && [ -f "$$TMP_VALE" ]; then \
		cp "$$TMP_VALE" "$(PLUGIN_DIR)/.vale.ini"; \
		rm -f "$$TMP_VALE"; \
	fi
	@if [ -n "$$ANTIGRAVITY_CSRF_TOKEN" ]; then \
		curl -sf -H "Content-Type: application/json" \
			-H "x-codeium-csrf-token: $$ANTIGRAVITY_CSRF_TOKEN" \
			-d '{"serverName": "speedgrapher_speedgrapher"}' \
			"http://$${ANTIGRAVITY_LS_ADDRESS:-localhost:5387}/exa.language_server_pb.LanguageServerService/RefreshMcpServers" >/dev/null && \
		echo "Refreshed speedgrapher_speedgrapher MCP server."; \
	fi
	@echo "Installed speedgrapher binary and synced plugin to $(PLUGIN_DIR)"

install: install-plugin

clean:
	@rm -f $(BINARY_DIR)/$(BINARY_NAME) $(BINARY_DIR)/$(BINARY_NAME).exe $(BINARY_DIR)/$(BINARY_NAME)-* coverage.out
	@rm -rf dist/

test: ui
	go test -v ./...

test-cov: ui
	go test -v -coverprofile=coverage.out ./...
	@echo "To view coverage report: go tool cover -html=coverage.out"

check: ui
	cd $(UI_DIR) && npm run smoke
	node --test bin/launch.test.mjs
	node --test $(UI_DIR)/src/modules/wire.test.mjs
	go vet ./...
	go test -race -count=1 ./...
	$(MAKE) license-check

snapshot:
	goreleaser release --snapshot --clean

release:
	goreleaser release --clean

# Usage: make bump-version VERSION=1.0.0
bump-version:
	@if [ "$(origin VERSION)" != "command line" ]; then \
		echo "Error: VERSION must be explicitly specified on the command line. Usage: make bump-version VERSION=1.0.0"; \
		exit 1; \
	fi
	git tag -a v$(VERSION) -m "Release v$(VERSION)"
	@echo "Created git tag v$(VERSION). Push with: git push origin v$(VERSION)"

license-check:
	addlicense -check -ignore 'styles/**' -ignore '**/node_modules/**' -ignore '**/dist/**' -ignore 'dist/**' .

.PHONY: ui build install-plugin install clean test test-cov check bump-version snapshot release license-check
