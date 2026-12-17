#!/usr/bin/env bash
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

set -euo pipefail

# Standard Cat-Verse MCP App release script.
# Usage: ./scripts/release.sh <X.Y.Z> [--push]

RAW_VERSION="${1:-}"
PUSH_FLAG="${2:-}"
VERSION="${RAW_VERSION#v}"

if [[ ! "${VERSION}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "Usage: $0 <X.Y.Z> [--push]" >&2
  exit 1
fi

TAG="v${VERSION}"
REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${REPO_ROOT}"

if [[ "$(git branch --show-current)" != "main" ]]; then
  echo "Error: releases must be cut from 'main' branch." >&2
  exit 1
fi
if [[ -n "$(git status --porcelain)" ]]; then
  echo "Error: working tree is not clean. Commit or stash changes first." >&2
  exit 1
fi
if git rev-parse "${TAG}" >/dev/null 2>&1; then
  echo "Error: tag ${TAG} already exists." >&2
  exit 1
fi

node -e '
const fs = require("node:fs");
const ver = process.argv[1];
for (const file of ["plugin.json", "internal/app/ui/package.json"]) {
  const data = JSON.parse(fs.readFileSync(file, "utf-8"));
  data.version = ver;
  fs.writeFileSync(file, JSON.stringify(data, null, 2) + "\n");
}
' "${VERSION}"

for skill in skills/*/SKILL.md; do
  [[ -f "${skill}" ]] || continue
  node -e '
  const fs = require("node:fs");
  const [file, ver] = process.argv.slice(1);
  const src = fs.readFileSync(file, "utf-8");
  fs.writeFileSync(file, src.replace(/^(\s*version:\s*")[^"]+(")/m, `$1${ver}$2`));
  ' "${skill}" "${VERSION}"
done

(cd internal/app/ui && npm run build)
go vet ./...
go test ./...
go build -o bin/speedgrapher ./cmd/speedgrapher
agy plugin validate --strict .

git add -A
git commit -m "Release ${TAG}"
git tag -a "${TAG}" -m "Release ${TAG}"

if [[ "${PUSH_FLAG}" == "--push" ]]; then
  git push origin main "${TAG}"
else
  echo "Ready! Push to trigger GitHub release workflow:"
  echo "  git push origin main ${TAG}"
fi
