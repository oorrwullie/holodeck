#!/bin/sh
# Run inside a fresh disposable jj-enabled workspace, never on the host.
set -eu
test "$(id -u)" = 10001
jj --version | grep -Eq '^jj 0\.48\.0(-[0-9a-f]+)?$'
cd /workspace
test ! -e jj-acceptance
mkdir jj-acceptance
cd jj-acceptance
git init -q -b main
git -c user.name=Fixture -c user.email=fixture@holodeck.invalid commit --allow-empty -qm base
base="$(git rev-parse HEAD)"
holodeck-jj-init jj-acceptance "$base"
printf 'accepted\n' > fixture.txt
jj describe -m 'acceptance change'
jj new
candidate="$(jj log --no-graph -r '@-' -T commit_id)"
test "$candidate" != "$base"
jj bookmark create acceptance -r "$candidate"
jj bookmark delete acceptance
jj undo
test "$(jj log --no-graph -r acceptance -T commit_id)" = "$candidate"
holodeck-jj-export jj-acceptance "$base" "$candidate" jj-acceptance.bundle
test "$(git show "$candidate:fixture.txt")" = accepted
git bundle verify /workspace/jj-acceptance.bundle
