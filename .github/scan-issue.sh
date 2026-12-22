#!/usr/bin/env bash
# Keeps one open issue, labelled "vulnerabilities", equal to a report of scan-published.sh: opens it,
# updates it (with a comment, so that watchers are notified) and closes it when the report is empty.
# usage: .github/scan-issue.sh REPORT   (needs gh, with GH_TOKEN and GH_REPO)
set -euo pipefail
label=vulnerabilities
issue=$(gh issue list --label "$label" --state open --limit 1 --json number -q '.[].number')

if [ ! -s "$1" ]; then
  if [ -n "$issue" ]; then
    gh issue close "$issue" --comment "The latest release of every image is clean now."
  fi
  exit 0
fi

body=$(mktemp)
trap 'rm "$body"' EXIT
{
  echo "The latest release of these images has high or critical vulnerabilities that already have a fix."
  echo "Update the affected dependency or base image and publish a patch version; see"
  echo "[Releases](https://github.com/$GH_REPO/blob/main/CONTRIBUTING.md#releases). This issue is updated every week and closes itself."
  echo
  cat "$1"
} >"$body"

if [ -z "$issue" ]; then
  gh label create "$label" --force --color d73a4a --description "Fixable vulnerabilities in published images" >/dev/null
  gh issue create --title "Vulnerabilities in the published images" --label "$label" --body-file "$body"
elif [ "$(gh issue view "$issue" --json body -q .body | tr -d '\r')" != "$(cat "$body")" ]; then
  gh issue edit "$issue" --body-file "$body"
  gh issue comment "$issue" --body "The list has changed."
fi
