#!/bin/sh
# Trusted local behavioral fixture. Does not build images or launch a service.
# Arguments: absolute native holodeck-snapshot and directory containing pinned jj.
set -eu
test "$#" = 2
case "$1:$2" in /*:/*) ;; *) exit 2;; esac
snapshot="$1"
export PATH="$2:$PATH"
here="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
root="$(mktemp -d /tmp/holodeck-jj.XXXXXXXX)"
trap 'rm -rf "$root"' EXIT HUP INT TERM
git init -q -b main "$root/source"
git -C "$root/source" -c user.name=Fixture -c user.email=fixture@invalid commit --allow-empty -qm parent
printf 'package fixture\n' > "$root/source/fixture.go"
git -C "$root/source" add fixture.go
git -C "$root/source" -c user.name=Fixture -c user.email=fixture@invalid commit -qm base
base="$(git -C "$root/source" rev-parse HEAD)"
tree="$(git -C "$root/source" rev-parse 'HEAD^{tree}')"
"$snapshot" "$root/source" "$base" > "$root/base.gz"
sha="$(sha256sum "$root/base.gz" | cut -d' ' -f1)"
"$snapshot" restore "$root/base.gz" "$base" "$tree" "$sha" "$root/project"
test "$(git -C "$root/project" rev-parse --is-shallow-repository)" = true
# Substitute only the fixed image root in temporary fixture copies.
for f in init export; do sed "s|/workspace|$root|g" "$here/jj-workspace-$f.sh" > "$root/$f.sh"; done
sh "$root/init.sh" project "$base" > "$root/init.json"
export JJ_CONFIG="$root/.holodeck-jj-config"
cd "$root/project"
printf 'accepted\n' > added.txt
jj describe -m 'useful change'
jj new
candidate="$(jj log --no-graph -r '@-' -T commit_id)"
sh "$root/export.sh" project "$base" "$candidate" changes.bundle > "$root/export.json"
python3 - "$root" "$base" "$candidate" <<'PY'
import json, sys, hashlib, pathlib
root = pathlib.Path(sys.argv[1])
init = json.loads((root / "init.json").read_text())
export = json.loads((root / "export.json").read_text())
assert init == {"base":sys.argv[2],"repository":"project","workflow":"jj"}
assert export["base"] == sys.argv[2] and export["commit"] == sys.argv[3]
assert export["bundle_sha256"] == hashlib.sha256((root / "changes.bundle").read_bytes()).hexdigest()
PY
git -C "$root/source" bundle verify "$root/changes.bundle"
git -C "$root/source" fetch "$root/changes.bundle" "refs/heads/holodeck-export-$candidate:refs/heads/review"
test "$(git -C "$root/source" rev-parse refs/heads/review)" = "$candidate"
test "$(git -C "$root/source" show review:added.txt)" = accepted
tree="$(git -C "$root/source" rev-parse 'review^{tree}')"
"$snapshot" "$root/project" "$candidate" > "$root/candidate.gz"
sha="$(sha256sum "$root/candidate.gz" | cut -d' ' -f1)"
"$snapshot" restore "$root/candidate.gz" "$candidate" "$tree" "$sha" "$root/independent"
test "$(cat "$root/independent/added.txt")" = accepted
printf 'Verified shallow restoration, JJ edit, bundle import, candidate checkpoint restoration.\n'
