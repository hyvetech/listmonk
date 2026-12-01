#!/bin/bash
set -uo pipefail

################################################
# fork: build, scan, upload and deploy the listmonk-brands image to a Docker
# Swarm service. Run from the repo root:
#
#   ./deploy.sh              # build, upload, deploy
#   ./deploy.sh --no-deploy  # build and upload only (load it later by hand)
#
# Settings come from ./deploy.env (not committed): copy deploy.env.example
# and fill it in for your server.
#
# The deploy (over ssh):
#   verify checksum -> docker load -> check version -> pg_dump backup ->
#   stop the service -> listmonk --upgrade -> start it on the new image ->
#   point the server's stack files at it -> health check.
# The service is down from "stop" until the new task is healthy (about a
# minute with the healthcheck). It's stopped, not run side by side, so two
# campaign managers never send at once and the old version never runs on a
# new schema.
#
# Needs locally: docker, trivy, ssh/scp, shasum. On the server: docker (Swarm
# mode), the Postgres container of PG_SERVICE, curl, sha256sum.
#
# To test the image locally:
#   docker run --rm --platform linux/amd64 listmonk-brands:<tag> ./listmonk --version
################################################
cd "$(dirname "$0")" || exit 1

if [ ! -f deploy.env ]; then
  echo "deploy.env is missing: copy deploy.env.example to deploy.env and fill it in."; exit 1
fi
# shellcheck source=/dev/null
. ./deploy.env

REPO=${REPO:-listmonk-brands}
PLATFORM=${PLATFORM:-linux/amd64}
REMOTE_BACKUP_KEEP=${REMOTE_BACKUP_KEEP:-10}
STACK_FILES=${STACK_FILES:-stack.yml}
missing=""
for v in HOST REMOTE_RELEASES REMOTE_BACKUPS REMOTE_STACK_DIR SERVICE PG_SERVICE DB DB_USER HEALTH_URL; do
  [ -n "${!v:-}" ] || missing="$missing $v"
done
[ -z "$missing" ] || { echo "deploy.env doesn't set:$missing"; exit 1; }

# Optional commands that open and close ssh access around the upload (e.g. a
# firewall rule). Empty: nothing to open.
open_ssh()  { [ -z "${SSH_OPEN_CMD:-}" ]  || eval "$SSH_OPEN_CMD"; }
close_ssh() { [ -z "${SSH_CLOSE_CMD:-}" ] || eval "$SSH_CLOSE_CMD"; }

DEPLOY=1
case "${1:-}" in
  "") ;;
  --no-deploy) DEPLOY=0 ;;
  *) echo "usage: $0 [--no-deploy]"; exit 1 ;;
esac

# The tag names a commit, so the build inputs must match it: no changes and
# no untracked files in what docker/Dockerfile.release copies.
BUILD_PATHS=(Makefile schema.sql permissions.json config.toml.sample docker-entrypoint.sh
  go.mod go.sum cmd internal models queries i18n static scripts/build-icons.py docker)
if ! git diff --quiet || ! git diff --cached --quiet \
    || [ -n "$(git ls-files --others --exclude-standard -- "${BUILD_PATHS[@]}")" ]; then
  echo "ABORT: uncommitted changes or untracked files in the build inputs. Commit them first:"
  git status --short -- "${BUILD_PATHS[@]}"; exit 1
fi
SHORTHASH=$(git rev-parse --short HEAD)
VERSION=$(git describe --tags --abbrev=0)           # e.g. v7.0.0-beta.1
IMG=$REPO:${VERSION#v}-$SHORTHASH
OUT=./_releases/$REPO-${VERSION#v}-$SHORTHASH.tar.gz
NAME=$(basename "$OUT")

echo "============================================================"
echo "$IMG"
echo "============================================================"
mkdir -p ./_releases

# build
if ! docker build --pull --platform $PLATFORM -f docker/Dockerfile.release \
    --build-arg LISTMONK_VERSION="$VERSION" --build-arg LAST_COMMIT="$SHORTHASH" -t "$IMG" .; then
  echo "Build failed"; exit 1
fi

# scan
echo "scanning image..."
vulns_json=$(trivy image --severity CRITICAL --format json -q "$IMG") \
  || { echo "ABORT: trivy (vulnerabilities) failed"; exit 1; }
secrets_json=$(trivy image --scanners secret --format json -q "$IMG") \
  || { echo "ABORT: trivy (secrets) failed"; exit 1; }
crit=$(grep -c '"VulnerabilityID"' <<<"$vulns_json" || true)
secrets=$(grep -c '"RuleID"' <<<"$secrets_json" || true)
echo "  CRITICAL vulns: $crit   secrets: $secrets"
if [ "$secrets" -gt 0 ]; then
  echo "ABORT: secrets found. Inspect: trivy image --scanners secret $IMG"; exit 1
fi
[ "$crit" -gt 0 ] && echo "  WARNING: $crit CRITICAL vulns (see: trivy image --severity CRITICAL $IMG)"

# package
echo "saving + gzipping..."
docker save "$IMG" | gzip -f > "$OUT" || { echo "save/gzip failed"; exit 1; }
echo "checksumming..."
( cd ./_releases && shasum -a 256 "$NAME" > "$NAME.sha256" )

# upload (and deploy) while the ssh port is open
echo "opening ssh access..."
open_ssh || { echo "could not open ssh access (SSH_OPEN_CMD)"; exit 1; }
trap close_ssh EXIT
trap 'echo "interrupted. If it was deploying, check: ssh $HOST docker service ls | grep $SERVICE"; exit 130' INT TERM

echo "uploading..."
if scp "$OUT" "$OUT.sha256" "$HOST:$REMOTE_RELEASES/"; then
  uploaded=1
else
  uploaded=0
fi

deployed=0
if [ $uploaded -eq 1 ] && [ $DEPLOY -eq 1 ]; then
  echo "deploying..."
  # The remote script gets its values as arguments; nothing here is secret.
  # ssh hands the command line to the remote shell, which splits it again:
  # quote each argument for it, so values with spaces stay one argument.
  REMOTE_ARGS=$(printf '%q ' "$IMG" "$NAME" "$SHORTHASH" "$REMOTE_RELEASES" "$REMOTE_BACKUPS" \
      "$REMOTE_STACK_DIR" "$SERVICE" "$PG_SERVICE" "$DB" "$DB_USER" "$HEALTH_URL" "$STACK_FILES" "$REMOTE_BACKUP_KEEP" "$REPO")
  if ssh "$HOST" "bash -s -- $REMOTE_ARGS" <<'REMOTE'
set -euo pipefail
IMG=$1 NAME=$2 SHORTHASH=$3 RELEASES=$4 BACKUPS=$5 STACK_DIR=$6 SERVICE=$7 PG_SERVICE=$8 DB=$9 DB_USER=${10} HEALTH_URL=${11}
STACK_FILES=${12} KEEP=${13} REPO=${14}

step() { echo "  [server] $*"; }

cd "$RELEASES"
step "verifying checksum..."
sha256sum -c "$NAME.sha256"

step "loading image..."
gunzip -c "$NAME" | docker load
docker run --rm "$IMG" ./listmonk --version | grep -F "#$SHORTHASH" \
  || { echo "image doesn't report #$SHORTHASH"; exit 1; }

PREV=$(docker service inspect "$SERVICE" --format '{{.Spec.TaskTemplate.ContainerSpec.Image}}')
PREV=${PREV%@*}   # drop the digest Swarm appends
step "current image: $PREV"
REPLICAS=$(docker service inspect "$SERVICE" --format '{{.Spec.Mode.Replicated.Replicas}}')
if [ "$PREV" = "$IMG" ] && [ "$REPLICAS" = "1" ]; then
  step "$SERVICE already runs $IMG; nothing to deploy."; exit 0
fi

PG=$(docker ps -q -f "label=com.docker.swarm.service.name=$PG_SERVICE" | head -n1)
[ -n "$PG" ] || { echo "no running container for $PG_SERVICE"; exit 1; }

step "backing up $DB..."
umask 077   # the dump holds subscriber data
mkdir -p "$BACKUPS"
rm -f "$BACKUPS"/*.part
DUMP=$BACKUPS/$DB-$(date -u +%Y%m%dT%H%M%SZ)-before-$SHORTHASH.dump
docker exec "$PG" pg_dump -h 127.0.0.1 -U "$DB_USER" -w -Fc "$DB" > "$DUMP.part"
[ -s "$DUMP.part" ] || { echo "empty backup"; rm -f "$DUMP.part"; exit 1; }
mv "$DUMP.part" "$DUMP"
step "  $DUMP ($(du -h "$DUMP" | cut -f1))"
ls -1t "$BACKUPS"/"$DB"-*.dump | tail -n +$((KEEP + 1)) | xargs -r rm -f

# If anything below fails, or the ssh session dies, start the service again
# on whatever image it has. Cleared once the new image is up.
restore_hint() {
  echo "Restore the database only if the old version fails on the upgraded schema. It loses"
  echo "everything written since the backup:"
  echo "  docker service scale $SERVICE=0"
  echo "  docker exec -i $PG pg_restore -h 127.0.0.1 -U $DB_USER -w --clean --if-exists -d $DB < $DUMP"
  echo "  docker service scale $SERVICE=1"
}
restart_service() {
  set +e                      # finish even if the session is gone
  trap '' HUP INT TERM PIPE   # (echo then fails, and that's fine)
  echo "Starting $SERVICE again (image: $(docker service inspect "$SERVICE" --format '{{.Spec.TaskTemplate.ContainerSpec.Image}}' 2>/dev/null))."
  docker service scale --detach=false "$SERVICE=1" >/dev/null 2>&1 \
    || echo "COULD NOT START $SERVICE. Run: docker service scale $SERVICE=1"
}
trap 'restart_service' EXIT
trap 'exit 1' HUP INT TERM PIPE

step "stopping $SERVICE..."
docker service scale --detach=false "$SERVICE=0" >/dev/null

step "upgrading the database (no-op if nothing is pending)..."
if ! docker run --rm --network "container:$PG" \
    -e LISTMONK_db__host=127.0.0.1 -e LISTMONK_db__port=5432 \
    -e LISTMONK_db__user="$DB_USER" -e LISTMONK_db__database="$DB" -e LISTMONK_db__ssl_mode=disable \
    "$IMG" ./listmonk --config '' --upgrade --yes; then
  echo "UPGRADE FAILED. $SERVICE goes back to $PREV."
  restore_hint
  exit 1
fi

step "starting $SERVICE on $IMG..."
if ! docker service update --detach=false --image "$IMG" --replicas 1 "$SERVICE" >/dev/null; then
  echo "SERVICE UPDATE FAILED. Check: docker service ps --no-trunc $SERVICE"
  echo "Back to the old image: docker service update --image $PREV --replicas 1 $SERVICE"
  restore_hint
  exit 1
fi
trap - EXIT
trap - HUP INT TERM PIPE

# Keep a later `docker stack deploy` from going back to the old image.
for f in $STACK_FILES; do
  f=$STACK_DIR/$f
  if [ ! -f "$f" ]; then
    step "WARNING: $f not found; set its image: line to $IMG by hand"
  elif grep -qE "^\s*image:\s*$REPO:" "$f"; then
    sed -i "s|^\(\s*image:\s*\)$REPO:.*|\1$IMG|" "$f"
    step "updated $f"
  else
    step "WARNING: no 'image: $REPO:...' line in $f; set it to $IMG by hand"
  fi
done

step "health check..."
ok=0
for i in $(seq 30); do
  if curl -sf -m 5 -o /dev/null "$HEALTH_URL"; then ok=1; break; fi
  sleep 2
done
[ $ok -eq 1 ] || { echo "HEALTH CHECK FAILED: $HEALTH_URL. Back: docker service update --image $PREV $SERVICE, and set image: $PREV in the stack files in $STACK_DIR"; exit 1; }

rm -f "$NAME" "$NAME.sha256"
step "live: $IMG (was $PREV)"
step "rollback: docker service update --image $PREV $SERVICE, and set image: $PREV in the stack files in $STACK_DIR"
step "backup: $DUMP"
REMOTE
  then
    deployed=1
  fi
fi

echo "closing ssh access..."
close_ssh
trap - EXIT

if [ $uploaded -eq 0 ]; then
  echo "UPLOAD FAILED. Archive kept at $OUT. Retry: scp $OUT $OUT.sha256 $HOST:$REMOTE_RELEASES/ (with ssh access open)"
  exit 1
fi

# The archive is on the server, so the local copy can go.
rm -f "$OUT" "$OUT.sha256"

if [ $DEPLOY -eq 0 ]; then
  echo "done. uploaded $IMG (not deployed). Rerun without --no-deploy, or load $REMOTE_RELEASES/$NAME by hand."
elif [ $deployed -eq 1 ]; then
  echo "done. $IMG is live."
else
  echo "DEPLOY FAILED (see the [server] lines above). The archive is in $REMOTE_RELEASES/$NAME on the server."
  echo "Check that $SERVICE is running: ssh $HOST docker service ls (with ssh access open)"
  exit 1
fi
