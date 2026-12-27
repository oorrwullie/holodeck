#!/bin/sh
# Compatibility bridge: the agent selects a jj commit, never invokes Git.
# Only runs inside a bounded, no-remote workspace.
set -eu
test "$#" -eq 4
project="$1"
base="$2"
candidate="$3"
output="$4"
case "$project" in ""|.*|*[!A-Za-z0-9._-]*) exit 2;; esac
case "$output" in ""|.*|*[!A-Za-z0-9._-]*) exit 2;; esac
case "$base$candidate" in *[!0-9a-f]*) exit 2;; esac
test "${#base}" -eq 40
test "${#candidate}" -eq 40
test "$base" != "$candidate"
cd "/workspace/$project"
test -d .jj
test -d .git
test -z "$(git remote)"
test "$(git rev-parse refs/heads/main)" = "$base"
test ! -e "/workspace/$output"
test ! -L "/workspace/$output"
export JJ_CONFIG=/workspace/.holodeck-jj-config
# A full immutable commit is required, and it must descend from the
# independently selected input boundary. Never export a working-copy alias.
test "$(jj log --no-graph -r "$candidate" -T commit_id)" = "$candidate"
git merge-base --is-ancestor "$base" "$candidate"
bookmark="holodeck-export-$candidate"
jj bookmark create "$bookmark" -r "$candidate" >&2
jj git export >&2
test "$(git rev-parse "refs/heads/$bookmark")" = "$candidate"
tree="$(git rev-parse "$candidate^{tree}")"
case "$tree" in *[!0-9a-f]*) exit 2;; esac
test "${#tree}" -eq 40
umask 077
tmp="$(mktemp -d /workspace/.jj-export.XXXXXXXX)"
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
git bundle create "$tmp/bundle" "refs/heads/$bookmark" "^$base"
# Link publishes without replacing an existing file.
ln "$tmp/bundle" "/workspace/$output"
sha="$(sha256sum "/workspace/$output")"
sha="${sha%% *}"
printf '{"base":"%s","commit":"%s","tree":"%s","bundle":"%s","bundle_sha256":"%s","bookmark":"%s"}\n' "$base" "$candidate" "$tree" "$output" "$sha" "$bookmark"
