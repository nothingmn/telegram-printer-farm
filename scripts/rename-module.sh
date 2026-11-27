#!/bin/sh
# Rename this module's identity, in every place it appears, in one command.
#
#   sh scripts/rename-module.sh <new-name> [owner]
#
# The identity is one string in four places, and they must agree:
#
#   1. the repository, and the folder this tree lives in
#        -> <new-name>
#   2. go.mod's module path
#        -> github.com/<owner>/<new-name>
#   3. the hardcoded fault domain in faults.go
#        -> com.github.aux.<owner>.<new-name>
#   4. name: in module.yaml
#        -> <new-name>
#
# plus every import path in every Go file and install.sh's MODULE. The host derives
# the namespace com.github.aux.<owner>.<repo> from the repository address an operator
# installs, and that namespace becomes the module's *route prefix*, so a rename after
# the first publish breaks every installed instance. This script refuses to run in a
# tree that has a git remote, which is the honest proxy for "somebody has installed
# it".
#
# The default owner is the placeholder this repository was generated with.
set -eu

NEW=${1:-}
OWNER=${2:-nothingmn}

if [ -z "$NEW" ]; then
	echo "usage: sh scripts/rename-module.sh <new-name> [owner]" >&2
	echo "  the name is lower case, digits and hyphens: telegram-farm-bot" >&2
	exit 2
fi

case "$NEW" in
*[!a-z0-9-]* | -* | *-)
	echo "FAIL  $NEW is not a name: lower case letters, digits and hyphens, not starting or ending with one." >&2
	exit 1
	;;
esac

case "$OWNER" in
*[!A-Za-z0-9-]*)
	echo "FAIL  $OWNER is not a GitHub owner." >&2
	exit 1
	;;
esac

HERE=$(cd "$(dirname "$0")/.." && pwd)
cd "$HERE"

if [ -d .git ] && [ -n "$(git remote 2> /dev/null)" ]; then
	echo "FAIL  this tree has a git remote, so somebody may have installed the module under its present"
	echo "      namespace. A rename changes that namespace, which is the module's route prefix: it breaks"
	echo "      every installed instance. Publish a new module instead of renaming this one."
	exit 1
fi

OLD=$(basename "$HERE")

if [ "$OLD" = "$NEW" ]; then
	echo "FAIL  this tree is already called $NEW." >&2
	exit 1
fi

OLD_MODULE=$(sed -n 's/^module //p' go.mod)
if [ -z "$OLD_MODULE" ]; then
	echo "FAIL  go.mod names no module, so this is not the tree it thinks it is." >&2
	exit 1
fi

OLD_OWNER=$(printf '%s' "$OLD_MODULE" | cut -d/ -f2)
NEW_MODULE="github.com/$OWNER/$NEW"
OLD_DOMAIN="com.github.aux.$OLD_OWNER.$OLD"
NEW_DOMAIN="com.github.aux.$OWNER.$NEW"

echo "renaming $OLD_MODULE to $NEW_MODULE"

# 1. Every Go file's import paths, which carry the module path.
find . -name '*.go' -not -path './.core/*' -print0 |
	xargs -0 sed -i "s#$OLD_MODULE#$NEW_MODULE#g"

# 2. go.mod's module path.
sed -i "s#^module .*#module $NEW_MODULE#" go.mod

# 3. The fault domain literal in faults.go, and nowhere else: it is one line in one
#    file, and the sdk refuses a domain that is not a namespace this module owns.
sed -i "s#$OLD_DOMAIN#$NEW_DOMAIN#g" faults.go

# 4. The manifest's name, which is also the binary name and the instance's name.
sed -i "s#^name: .*#name: $NEW#" module.yaml

# The local installer's idea of the module path, and the release asset name.
if [ -f install.sh ]; then
	sed -i "s#^MODULE=.*#MODULE=$NEW_MODULE#" install.sh
	sed -i "s#^NAME=.*#NAME=$NEW#" install.sh
fi

# 5. The folder, which is the repository's name. Done last, from the parent, so a
#    failure above leaves the tree where it was.
echo "moving $HERE to $(dirname "$HERE")/$NEW"
cd ..
mv "$OLD" "$NEW"

cat << DONE

renamed. What to check before the first commit:

  1. cd $(dirname "$HERE")/$NEW && grep -rn "$OLD_MODULE\\|$OLD_DOMAIN" . --exclude-dir=.core
     (nothing should print)
  2. the four gates, in the Go container (docs/agent-contract.md §4)
  3. the namespace the host will derive is $NEW_DOMAIN
     - it appears in faults.go, and every refusal code starts with it
DONE
