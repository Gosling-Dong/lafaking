#!/usr/bin/env bash
# api-push.sh — 通过 GitHub API 推送本地提交差异到远端新分支（绕过被墙的 git transport）
# 用法: bash scripts/api-push.sh <base-branch> <new-branch> <local-range>
set -euo pipefail
BASE_BRANCH="${1:-main}"
NEW_BRANCH="${2:-feat/p3-ops}"
RANGE="${3:-HEAD~1..HEAD}"
REPO="Gosling-Dong/lafaking"
TOKEN="$(cat /tmp/gh_token)"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

api() { curl -s -m 30 -H "Authorization: token $TOKEN" -H "Content-Type: application/json" "$@"; }

BASE_SHA=$(api "https://api.github.com/repos/$REPO/git/ref/heads/$BASE_BRANCH" | python3 -c "import json,sys;print(json.load(sys.stdin)['object']['sha'])")
echo "base: $BASE_SHA ($BASE_BRANCH)"

# 1. 收集变更文件并上传 blob
FILES=$(git diff --name-only "$RANGE")
TREE_ITEMS="[]"
for f in $FILES; do
  CONTENT_B64=$(git show "HEAD:$f" | base64)
  BLOB_SHA=$(api -X POST "https://api.github.com/repos/$REPO/git/blobs" \
    -d "{\"content\":\"$CONTENT_B64\",\"encoding\":\"base64\"}" | python3 -c "import json,sys;print(json.load(sys.stdin)['sha'])")
  MODE=$(git show "HEAD:$f" >/dev/null 2>&1; git ls-tree HEAD -- "$f" | awk '{print $1}')
  TREE_ITEMS=$(echo "$TREE_ITEMS" | python3 -c "
import json,sys
items=json.load(sys.stdin)
items.append({'path':'$f','mode':'$MODE','type':'blob','sha':'$BLOB_SHA'})
print(json.dumps(items))")
  echo "blob: $f -> $BLOB_SHA"
done

BASE_TREE=$(api "https://api.github.com/repos/$REPO/git/commits/$BASE_SHA" | python3 -c "import json,sys;print(json.load(sys.stdin)['tree']['sha'])")
NEW_TREE=$(api -X POST "https://api.github.com/repos/$REPO/git/trees" \
  -d "{\"base_tree\":\"$BASE_TREE\",\"tree\":$TREE_ITEMS}" | python3 -c "import json,sys;print(json.load(sys.stdin)['sha'])")
echo "tree: $NEW_TREE"

MSG=$(git log -1 --pretty=%B "$RANGE" | head -1)
BODY=$(python3 -c "
import json
print(json.dumps({'message':'''$MSG''','tree':'$NEW_TREE','parents':['$BASE_SHA']}))")
COMMIT_SHA=$(api -X POST "https://api.github.com/repos/$REPO/git/commits" -d "$BODY" | python3 -c "import json,sys;print(json.load(sys.stdin)['sha'])")
echo "commit: $COMMIT_SHA"

# 4. 创建分支 ref；已存在则 fast-forward 更新
CREATE_RES=$(api -X POST "https://api.github.com/repos/$REPO/git/refs" \
  -d "{\"ref\":\"refs/heads/$NEW_BRANCH\",\"sha\":\"$COMMIT_SHA\"}")
if echo "$CREATE_RES" | grep -q '"object"'; then
  echo "ref created"
else
  api -X PATCH "https://api.github.com/repos/$REPO/git/refs/heads/$NEW_BRANCH" \
    -d "{\"sha\":\"$COMMIT_SHA\",\"force\":false}" | python3 -c "import json,sys;d=json.load(sys.stdin);print('ref updated' if 'object' in d else d)"
fi
