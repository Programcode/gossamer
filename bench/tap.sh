#!/bin/sh
# Tap to play in a real browser. The site and the proxy get a container each, without internet.
set -e
cd "$(dirname "$0")/.."
N=gsm-tap-$$
NODE=$(readlink -f "$(command -v node)")
docker network inspect gsm-bench >/dev/null 2>&1 || docker network create --internal --subnet 172.31.99.0/24 gsm-bench >/dev/null
docker volume create $N >/dev/null
trap 'docker rm -f $N-site >/dev/null 2>&1; docker volume rm $N >/dev/null' EXIT
run() { docker run --rm --network gsm-bench --shm-size 1g -v $N:/shared -v "$PWD:$PWD" -v "$NODE:/node:ro" -v /usr:/usr:ro -v /opt:/opt:ro -v /etc/ssl:/etc/ssl:ro -v /etc/fonts:/etc/fonts:ro -v /etc/alternatives:/etc/alternatives:ro -e HOME=/tmp -w "$PWD/bench" "$@"; }
run -d --name $N-site gossamer-bench /node tap.mjs origin >/dev/null
run -e SHOT="$SHOT" -e DEBUG="$DEBUG" --add-host "clips.test:$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $N-site)" gossamer-bench timeout 90 /node tap.mjs
