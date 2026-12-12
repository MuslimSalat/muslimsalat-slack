#!/bin/bash
# Deploys the two Slack apps, MuslimSalat (slack.muslimsalat.com) and GlobalQuran (slack.globalquran.com), on the
# GQ server as one Traefik service, beside the MCP server and the Discord bot (muslimsalat-discord/deploy/deploy.sh),
# in the same way. The container tells the two apps apart by host name.
#
#   deploy.sh IMAGE      starts the new container beside the running one, waits until it is healthy,
#                        then stops the old one (no downtime: both answer Slack for a few seconds, and the
#                        reminders move to the new one when the old one releases the lock in /data)
#   deploy.sh - off      removes the app's containers (its data volume is kept)
#
# It touches nothing of muslimsalat.com's or globalquran.com's own routes: the host rule is exactly the two
# slack. host names.
# Needs on the server: the globalquran network.
# Environment (from GitHub Actions secrets, or by hand from /root/.config/muslimsalat-slack.env:
#   set -a; . /root/.config/muslimsalat-slack.env; set +a; bash deploy.sh muslimsalat-slack:<sha>):
#   SLACK_CLIENT_ID, SLACK_CLIENT_SECRET, SLACK_SIGNING_SECRET, SLACK_APP_ID   the MuslimSalat app, from api.slack.com
#   QURAN_SLACK_CLIENT_ID, QURAN_SLACK_CLIENT_SECRET, QURAN_SLACK_SIGNING_SECRET, QURAN_SLACK_APP_ID   the GlobalQuran app
#   TOKEN_KEY                      32 random bytes as hex (openssl rand -hex 32): encrypts the workspaces' tokens.
#                                  Never change it: stored installs would no longer open.
#   MUSLIMSALAT_SLACK_API_KEY      the app's MuslimSalat key (ms_slack_...), sent as X-API-Key
#   GLOBALQURAN_SLACK_API_KEY      the app's Global Quran key (gq_slack_...), sent as X-API-Key
#   SUPPORT_EMAIL                  optional (default info@globalquran.com)
set -euo pipefail

IMAGE=${1:?image}
MODE=${2:-live}
NAME=muslimsalat-slack
HOST=${SLACK_HOST:-slack.muslimsalat.com}
QURAN_HOST=${QURAN_SLACK_HOST:-slack.globalquran.com}
VOLUME=${NAME}-data
APP_LABEL=com.muslimsalat.app=$NAME
running() { docker ps -aq --filter "label=$APP_LABEL"; }

case "$MODE" in
  off) ids=$(running); [ -n "$ids" ] && docker rm -f $ids >/dev/null; echo "$NAME removed (volume $VOLUME kept)"; exit 0 ;;
  live) ;;
  *) echo "unknown mode: $MODE" >&2; exit 1 ;;
esac
for v in TOKEN_KEY MUSLIMSALAT_SLACK_API_KEY GLOBALQURAN_SLACK_API_KEY; do
  [ -n "${!v:-}" ] || { echo "$v is not set: refusing to deploy." >&2; exit 1; }
done
for v in SLACK_CLIENT_ID SLACK_CLIENT_SECRET SLACK_SIGNING_SECRET QURAN_SLACK_CLIENT_ID QURAN_SLACK_CLIENT_SECRET QURAN_SLACK_SIGNING_SECRET; do
  [ -n "${!v:-}" ] || echo "warning: $v is not set: the pages work, Slack's requests are refused until it is." >&2
done
# Each service has its own key with its own prefix, so a wrong or inherited key can never be used by mistake.
case "$MUSLIMSALAT_SLACK_API_KEY" in ms_slack_*) ;; *) echo "MUSLIMSALAT_SLACK_API_KEY does not look like the app's key (ms_slack_...); refusing." >&2; exit 1 ;; esac
case "$GLOBALQURAN_SLACK_API_KEY" in gq_slack_*) ;; *) echo "GLOBALQURAN_SLACK_API_KEY does not look like the app's key (gq_slack_...); refusing." >&2; exit 1 ;; esac
[ ${#TOKEN_KEY} -eq 64 ] || { echo "TOKEN_KEY must be 64 hex characters; refusing." >&2; exit 1; }

if [ -n "${REGISTRY_TOKEN:-}" ]; then
  echo "$REGISTRY_TOKEN" | docker login "${REGISTRY:-ghcr.io}" -u "${REGISTRY_USER:-github-actions}" --password-stdin
fi
# an image built on the server itself (docker build <repo url>) is used as it is
docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull "$IMAGE"
docker volume create "$VOLUME" >/dev/null
# the image runs as uid 1001; a new volume belongs to root
docker run --rm -v "$VOLUME:/data" alpine:latest chown 1001:1001 /data

env_file=$(mktemp)
trap 'rm -f "$env_file"' EXIT
chmod 600 "$env_file"
{
  echo "SLACK_CLIENT_ID=${SLACK_CLIENT_ID:-}"
  echo "SLACK_CLIENT_SECRET=${SLACK_CLIENT_SECRET:-}"
  echo "SLACK_SIGNING_SECRET=${SLACK_SIGNING_SECRET:-}"
  echo "SLACK_APP_ID=${SLACK_APP_ID:-}"
  echo "QURAN_SLACK_CLIENT_ID=${QURAN_SLACK_CLIENT_ID:-}"
  echo "QURAN_SLACK_CLIENT_SECRET=${QURAN_SLACK_CLIENT_SECRET:-}"
  echo "QURAN_SLACK_SIGNING_SECRET=${QURAN_SLACK_SIGNING_SECRET:-}"
  echo "QURAN_SLACK_APP_ID=${QURAN_SLACK_APP_ID:-}"
  echo "TOKEN_KEY=$TOKEN_KEY"
  echo "BASE_URL=https://$HOST"
  echo "QURAN_BASE_URL=https://$QURAN_HOST"
  echo "MUSLIMSALAT_API_KEY=$MUSLIMSALAT_SLACK_API_KEY"
  echo "MUSLIMSALAT_API_URL=https://muslimsalat.com"
  echo "GLOBALQURAN_API_KEY=$GLOBALQURAN_SLACK_API_KEY"
  echo "GLOBALQURAN_API_URL=https://api.globalquran.com"
  [ -n "${SUPPORT_EMAIL:-}" ] && echo "SUPPORT_EMAIL=$SUPPORT_EMAIL"
  true
} > "$env_file"
logs=(--log-opt max-size=10m --log-opt max-file=3)

# check a candidate before touching the running one (it serves health only: no reminders)
docker rm -f "$NAME-next" 2>/dev/null || true
docker run -d --name "$NAME-next" --network globalquran --env-file "$env_file" -e REMINDERS=0 "${logs[@]}" \
  -v "$VOLUME:/data" "$IMAGE" >/dev/null
ok=
until_s=$((SECONDS + 60))
while [ $SECONDS -lt $until_s ]; do
  if docker exec "$NAME-next" curl -fs -m 10 http://localhost:8080/health >/dev/null; then ok=1; break; fi
  sleep 2
done
if [ -z "$ok" ]; then
  docker logs --tail 50 "$NAME-next" || true
  docker rm -f "$NAME-next" >/dev/null
  echo "The new container failed its check; nothing was changed." >&2
  exit 1
fi
docker rm -f "$NAME-next" >/dev/null

rule="Host(\`$HOST\`) || Host(\`$QURAN_HOST\`)"
labels=(--label "$APP_LABEL" --label traefik.enable=true --label "traefik.http.services.$NAME.loadbalancer.server.port=8080")
for ep in web websecure; do
  labels+=(--label "traefik.http.routers.$NAME-$ep.rule=$rule" --label "traefik.http.routers.$NAME-$ep.entrypoints=$ep" --label "traefik.http.routers.$NAME-$ep.service=$NAME")
done
labels+=(--label "traefik.http.routers.$NAME-websecure.tls=true")
health=(--health-cmd "curl -fs http://localhost:8080/health" --health-interval 5s --health-timeout 3s --health-retries 3 --health-start-period 10s --stop-timeout 30)

old=$(running)
new="$NAME-$(date -u +%Y%m%d%H%M%S)"
docker run -d --name "$new" --restart unless-stopped --network globalquran --env-file "$env_file" -v "$VOLUME:/data" \
  "${logs[@]}" "${labels[@]}" "${health[@]}" "$IMAGE" >/dev/null
ok=
for _ in $(seq 1 30); do
  if [ "$(docker inspect -f '{{.State.Health.Status}}' "$new" 2>/dev/null)" = healthy ]; then ok=1; break; fi
  sleep 2
done
if [ -z "$ok" ]; then
  docker logs --tail 50 "$new" || true
  docker rm -f "$new" >/dev/null
  echo "The new container did not become healthy; it was removed and nothing else changed." >&2
  exit 1
fi
if [ -n "$old" ]; then
  sleep 5 # let Traefik pick up the new container
  docker stop $old >/dev/null # SIGTERM: it finishes posting and releases the lock
  docker rm $old >/dev/null
fi
# the new container now holds the lock and posts the reminders
for _ in $(seq 1 15); do
  if docker exec "$new" curl -fs http://localhost:8080/health | grep -q '"reminders_here":true'; then
    echo "$NAME is running as $new on $HOST and $QURAN_HOST and posts the reminders"; exit 0
  fi
  sleep 2
done
echo "$NAME is running as $new on $HOST, but has not taken over the reminders yet; check: docker logs $new" >&2
exit 1
