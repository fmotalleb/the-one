#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
image=the-one-test-$$
app=the-one-app-test-$$
container=
cleanup() {
    if [[ -n "$container" ]]; then
        docker logs "$container" || true
        docker rm -f "$container" >/dev/null || true
    fi
    docker image rm "$app" "$image" >/dev/null 2>&1 || true
    rm -rf -- "$work"
}
trap cleanup EXIT

arch=$(go env GOARCH)
CGO_ENABLED=0 GOOS=linux go build -o "$work/linux/$arch/the-one" .
docker build -t "$image" -f Dockerfile "$work"
docker build -t "$app" --build-arg INIT_IMAGE="$image" examples
docker run --rm "$app" validate -c /config.yaml

wait_for() {
    for ((i=0; i<100; i++)); do
        if "$@"; then return 0; fi
        sleep .1
    done
    echo "Timed out waiting for $*" >&2
    return 1
}
has_log() { docker logs "$container" 2>&1 | grep -F "$1" >/dev/null; }
healthy() { docker exec "$container" /the-one status -c /config.yaml | grep -E '^web +normal +healthy' >/dev/null; }
start_fixture() {
    container=$(docker run -d --network none -v "$PWD/integration/$1.yaml:/fixture.yaml:ro" "$app" -c /fixture.yaml)
}
finish() {
    local code
    code=$(timeout 10 docker wait "$container")
    [[ $code == "$1" ]]
    logs=$(docker logs "$container" 2>&1)
    docker rm "$container" >/dev/null
    container=
}

container=$(docker run -d --network none "$app")
wait_for healthy
docker exec "$container" /bin/sh -c 'test "$(cat /proc/1/comm)" = the-one'
docker kill -s TERM "$container" >/dev/null
finish 0
echo "example and live status passed"

start_fixture failure
finish 1
[[ $(grep -c '^attempted$' <<<"$logs") == 3 ]]
[[ $logs == *sibling-stopped* && $logs != *dependent-started* ]]
echo "retry exhaustion and sibling shutdown passed"

start_fixture shutdown
wait_for has_log child-ready
wait_for docker exec "$container" /bin/sh -c 'test ! -e "/proc/$(cat /tmp/orphan)"'
docker kill -s INT "$container" >/dev/null
finish 0
[[ $logs == *child-stopped*parent-stopped* ]]
echo "orphan reaping and reverse shutdown passed"

start_fixture stubborn
wait_for has_log stubborn-ready
docker kill -s TERM "$container" >/dev/null
finish 0
[[ $logs == *"forcing shutdown"* ]]
echo "grace period escalation passed"
