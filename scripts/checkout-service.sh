#!/usr/bin/env bash
# Reproduce the local merge until the integration revision is published.
set -euo pipefail
target=${1:?destination}
rev=$(cat sandbox-service.rev)
git clone --no-checkout https://github.com/jseguillon/n8n-sandbox-service-substrate.git "$target"
cd "$target"
if git cat-file -e "$rev^{commit}" 2>/dev/null; then
	git checkout --detach "$rev"
	exit
fi
git checkout --detach 08228c15aeeced2e84f87b1d478f17215965e06a
git fetch https://github.com/n8n-io/n8n-sandbox-service.git 65a48f56f852ba75f69a54945074b780ffc8c2eb
git -c user.name=bootstrap -c user.email=bootstrap@example.invalid merge --no-commit FETCH_HEAD || {
	[[ $(git diff --name-only --diff-filter=U) == docs/configuration.md ]]
	sed -i '/^<<<<<<< /d; /^=======$/s/.*//; /^>>>>>>> /d' docs/configuration.md
	git add docs/configuration.md
}
[[ $(git write-tree) == 3fa2f295a6f06942845c00748e6cb33372bec6f4 ]]
