#!/usr/bin/env bash
# Tests the decisions of scripts/patch-release.sh in throwaway repositories.
# gh is replaced by a stub that reports green checks and refuses everything
# else, and DRY_RUN=1 stops before a tag is created.
set -Eeuo pipefail
cd "$(dirname "$0")/../.."
script=$PWD/scripts/patch-release.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
case "$*" in
  *check-runs*) printf 'ci\tcompleted\tsuccess\n' ;;
  */status*) echo "0 pending" ;;
  *) echo "unexpected call: gh $*" >&2; exit 1 ;;
esac
STUB
chmod +x "$tmp/bin/gh"
export PATH="$tmp/bin:$PATH" REPO=example/repo DRY_RUN=1
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
unset GITHUB_STEP_SUMMARY

commit() { git commit -q --allow-empty -F -; }

# new_repo creates a repository with a release v1.0.0 and enters it.
new_repo() {
  cd "$(mktemp -d "$tmp/repo.XXXXXX")"
  git init -q -b main
  commit <<<"chore: first"
  git tag v1.0.0
}

failures=0
# expect NAME TEXT runs the script and looks for TEXT in its output.
expect() {
  local out
  if out=$(bash "$script" 2>&1) && [[ $out == *"$2"* ]]; then
    echo "ok: $1"
  else
    printf 'FAILED: %s: want "%s", got:\n%s\n' "$1" "$2" "${out:0:500}" >&2
    failures=$((failures + 1))
  fi
}

new_repo
expect "no changes" "No changes since v1.0.0"

commit <<<"fix: a bug"
expect "fixes are released" "Releasing v1.0.1: 1 commit(s)"

commit <<<"feat(ui): a feature"
expect "features are not released" "New features since v1.0.0"

new_repo
commit <<<"fix!: a breaking fix"
expect "breaking change in the subject" "Breaking change since v1.0.0"

# The newest commit has the footer, followed by far more log output than a
# pipe holds: a reader that stops at the first match must not hide it.
new_repo
filler=$(printf 'x%.0s' {1..20000})
for i in {1..30}; do
  commit <<<"fix: change $i"$'\n\n'"$filler"
done
commit <<<$'fix: change the report\n\nBREAKING CHANGE: the report has a new format'
expect "breaking change in a footer of a long log" "Breaking change since v1.0.0"

exit $((failures > 0))
