#!/bin/sh
# Block lists the benchmark serves to both proxies. Run once before run.mjs.
set -e
cd "$(dirname "$0")"; mkdir -p extra
get() { curl -fsSL -o "extra/$(echo "$1" | sed 's#https://##; s#/#_#g')" "$1"; }
get https://cdn.jsdelivr.net/gh/hagezi/dns-blocklists@latest/wildcard/pro-onlydomains.txt
get https://easylist.to/easylist/easylist.txt
get https://easylist.to/easylist/easyprivacy.txt
for h in api.ipify.org api4.ipify.org api.seeip.org; do printf 203.0.113.9 > "extra/${h}_"; done
