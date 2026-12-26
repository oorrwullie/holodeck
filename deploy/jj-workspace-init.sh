#!/bin/sh
# Run only inside the isolated workspace after exact checkpoint restoration.
set -eu
test "$#" -eq 2
project="$1"
base="$2"
case "$project" in ""|.*|*/*) exit 2;; esac
cd "/workspace/$project"
test -d .git
test ! -e .jj
test "$(git rev-parse HEAD)" = "$base"
test -z "$(git remote)"
test -z "$(git status --porcelain)"
export JJ_CONFIG=/workspace/.holodeck-jj-config
test ! -e "$JJ_CONFIG"
umask 077
mkdir "$JJ_CONFIG"
cat > "$JJ_CONFIG/config.toml" <<'EOF'
[user]
name = "Holodeck Agent"
email = "agent@holodeck.invalid"
[ui]
paginate = "never"
EOF
jj git init --colocate
test "$(jj log --no-graph -r '@-' -T commit_id)" = "$base"
jj status
