#!/bin/bash
set -euo pipefail

################################################
# fork: build the listmonk-brands image for amd64 and arm64, scan it and push
# it to Docker Hub. Run from the repo root of the public repo, so the
# image's commit is one anyone can look up:
#
#   ./release-image.sh 1              # pushes <version>-brands.1 and latest
#   ./release-image.sh 2 --no-latest  # pushes <version>-brands.2 only
#
# <version> is the upstream release this branch is built on (the nearest
# tag, e.g. v7.0.0-beta.1 -> 7.0.0-beta.1-brands.1). The number counts this
# fork's releases on that version. A tag that's already on Docker Hub is
# never overwritten.
#
# Settings (environment):
#   IMAGE                 default hyvetech/listmonk-brands
#   PLATFORMS             default linux/amd64,linux/arm64
#   SOURCE_URL            default https://github.com/hyvetech/listmonk
#   DOCKERHUB_USER        with DOCKERHUB_TOKEN_FILE: log in first, reading
#   DOCKERHUB_TOKEN_FILE  the access token from the file (never printed).
#                         Without them, the current `docker login` is used.
#
# Needs: docker with buildx, trivy, git.
################################################
cd "$(dirname "$0")"

IMAGE=${IMAGE:-hyvetech/listmonk-brands}
PLATFORMS=${PLATFORMS:-linux/amd64,linux/arm64}
SOURCE_URL=${SOURCE_URL:-https://github.com/hyvetech/listmonk}
BUILDER=listmonk-release

usage() { echo "usage: $0 <release number> [--no-latest]"; exit 1; }
N=${1:-}
[[ "$N" =~ ^[1-9][0-9]*$ ]] || usage
LATEST=1
case "${2:-}" in
  "") ;;
  --no-latest) LATEST=0 ;;
  *) usage ;;
esac

# The tag names a commit, so the build inputs must match it: no changes and
# no untracked files in what docker/Dockerfile.release copies.
BUILD_PATHS=(Makefile schema.sql permissions.json config.toml.sample docker-entrypoint.sh
  go.mod go.sum cmd internal models queries i18n static scripts/build-icons.py docker)
if ! git diff --quiet || ! git diff --cached --quiet \
    || [ -n "$(git ls-files --others --exclude-standard -- "${BUILD_PATHS[@]}")" ]; then
  echo "ABORT: uncommitted changes or untracked files in the build inputs. Commit them first:"
  git status --short; exit 1
fi
# ...and the commit must be pushed, so the image's source can be looked up.
git fetch -q || { echo "ABORT: git fetch failed"; exit 1; }
if [ -z "$(git branch -r --contains HEAD)" ]; then
  echo "ABORT: HEAD isn't on any remote branch. Push it first."; exit 1
fi

VERSION=$(git describe --tags --abbrev=0)   # e.g. v7.0.0-beta.1
COMMIT=$(git rev-parse --short HEAD)
FULL_COMMIT=$(git rev-parse HEAD)
TAG=${VERSION#v}-brands.$N
TAGS=(-t "$IMAGE:$TAG")
[ $LATEST -eq 1 ] && TAGS+=(-t "$IMAGE:latest")

echo "============================================================"
echo "$IMAGE:$TAG  (commit $COMMIT$([ $LATEST -eq 1 ] && echo ', also latest'))"
echo "============================================================"

if [ -n "${DOCKERHUB_TOKEN_FILE:-}" ]; then
  [ -n "${DOCKERHUB_USER:-}" ] || { echo "ABORT: DOCKERHUB_TOKEN_FILE needs DOCKERHUB_USER"; exit 1; }
  docker login -u "$DOCKERHUB_USER" --password-stdin < "$DOCKERHUB_TOKEN_FILE" >/dev/null \
    || { echo "ABORT: docker login failed"; exit 1; }
  echo "logged in to Docker Hub as $DOCKERHUB_USER"
fi

# Never overwrite a release tag. Go on only if Docker Hub says the tag
# doesn't exist; any other failure (network, login, rate limit) stops here.
if err=$(docker buildx imagetools inspect "$IMAGE:$TAG" 2>&1 >/dev/null); then
  echo "ABORT: $IMAGE:$TAG is already on Docker Hub. Use the next release number."; exit 1
elif ! grep -qiE 'not found|manifest unknown' <<<"$err"; then
  echo "ABORT: couldn't check whether $IMAGE:$TAG exists:"; echo "$err"; exit 1
fi

# Multi-platform builds need a docker-container builder; it also caches
# between the scan build and the push.
docker buildx inspect "$BUILDER" >/dev/null 2>&1 \
  || docker buildx create --name "$BUILDER" --driver docker-container >/dev/null

BUILD_ARGS=(--builder "$BUILDER" -f docker/Dockerfile.release
  --build-arg LISTMONK_VERSION="$VERSION" --build-arg LAST_COMMIT="$COMMIT"
  --label org.opencontainers.image.source="$SOURCE_URL"
  --label org.opencontainers.image.revision="$FULL_COMMIT"
  --label org.opencontainers.image.version="$TAG"
  --label org.opencontainers.image.licenses=AGPL-3.0)

# Build one platform locally and scan it before anything is pushed.
SCAN=$IMAGE:scan-$COMMIT
echo "building $SCAN for scanning..."
docker buildx build "${BUILD_ARGS[@]}" --pull --platform linux/amd64 --load -t "$SCAN" . \
  || { echo "ABORT: build failed"; exit 1; }
[ "$(docker run --rm "$SCAN" ./listmonk --version 2>/dev/null | head -1)" != "" ] \
  || { echo "ABORT: the image's listmonk doesn't run"; exit 1; }

echo "scanning..."
vulns_json=$(trivy image --severity CRITICAL --format json -q "$SCAN") \
  || { echo "ABORT: trivy (vulnerabilities) failed"; exit 1; }
secrets_json=$(trivy image --scanners secret --format json -q "$SCAN") \
  || { echo "ABORT: trivy (secrets) failed"; exit 1; }
crit=$(grep -c '"VulnerabilityID"' <<<"$vulns_json" || true)
secrets=$(grep -c '"RuleID"' <<<"$secrets_json" || true)
echo "  CRITICAL vulns: $crit   secrets: $secrets"
if [ "$secrets" -gt 0 ]; then
  echo "ABORT: secrets found. Inspect: trivy image --scanners secret $SCAN"; exit 1
fi
if [ "$crit" -gt 0 ]; then
  echo "ABORT: $crit CRITICAL vulns. Inspect: trivy image --severity CRITICAL $SCAN"; exit 1
fi
docker rmi "$SCAN" >/dev/null

echo "building $PLATFORMS and pushing..."
docker buildx build "${BUILD_ARGS[@]}" --platform "$PLATFORMS" --sbom=true --provenance=true \
  "${TAGS[@]}" --push . || { echo "ABORT: build or push failed"; exit 1; }

echo "pushed:"
docker buildx imagetools inspect "$IMAGE:$TAG" | grep -E '^Name:|Platform:' | grep -v unknown
echo
echo "Check it: docker run --rm $IMAGE:$TAG ./listmonk --version"
