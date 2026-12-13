#!/usr/bin/env bash
# hugr_node's source (spec 024). A release node's hugr_node comes from hugr-node's repository on GitHub Pages (hugr-node
# spec 058), the umbrella's default. A commit's dist (HUGR_NODE_DIST) has no release there: the run builds the same
# static repository from it with hugr-node's scripts/extension_repository.py - signed with a key made for the run and
# dropped after signing - and serves it over https (the run's CA, in the platform's bundle) from a pod in hugr-repo.

REPO_NS=hugr-repo
PAGES_REPO_URL=https://hugr-lab.github.io/hugr-node/repository

# node_repository: HUGR_REPO_URL (the source hugr) and NODE_EXT_VERSION (hugr_node's version) for the platform's
# values; with a dist, its repository built and served first
node_repository() {
	if [ -z "${HUGR_NODE_DIST:-}" ]; then
		HUGR_REPO_URL="$PAGES_REPO_URL" NODE_EXT_VERSION="$NODE_VERSION"
		ok "hugr_node from hugr-node's repository at $PAGES_REPO_URL, release $NODE_VERSION"
		return
	fi
	step "hugr_node's repository from the dist (spec 024): signed with a run key, served in $REPO_NS"
	local script="$NODE_SRC/scripts/extension_repository.py" dir="$WORK/node-repo"
	[ -f "$script" ] || fail "$NODE_SRC has no scripts/extension_repository.py (hugr-node spec 058)"
	NODE_EXT_VERSION="$(python3 -c 'import json, sys; print(json.loads(sys.argv[1])["extension_version"])' \
		"$(python3 "$NODE_SRC/scripts/ext_footer.py" "$DIST/hugr_node.duckdb_extension")")" ||
		fail "the dist's hugr_node version"
	rm -rf "$dir" && mkdir -p "$dir/release" "$dir/image"
	# the key lives in the script's temporary directory only: what is left is the public key and the signed file
	python3 "$script" sign --pub-out "$dir/release/hugr_node-$NODE_EXT_VERSION.pem" --out "$dir/release" \
		"$DIST/hugr_node.duckdb_extension" >"$dir/sign.log" 2>&1 || { cat "$dir/sign.log" >&2; fail "the dist signed"; }
	python3 "$script" site --out "$dir/image/site" --release "$NODE_EXT_VERSION=$dir/release" >"$dir/site.log" 2>&1 ||
		{ cat "$dir/site.log" >&2; fail "the repository built from the dist"; }
	python3 "$script" verify "$dir/image/site" >"$dir/verify.log" 2>&1 ||
		{ cat "$dir/verify.log" >&2; fail "the repository built from the dist does not verify"; }
	cat >"$dir/image/default.conf" <<'CONF'
server {
    listen 8443 ssl;
    ssl_certificate /etc/repo-tls/tls.crt;
    ssl_certificate_key /etc/repo-tls/tls.key;
    root /usr/share/nginx/html;
    location / { try_files $uri =404; }
}
CONF
	cat >"$dir/image/Dockerfile" <<'DOCKER'
FROM nginxinc/nginx-unprivileged:1.29-alpine
COPY default.conf /etc/nginx/conf.d/default.conf
COPY site /usr/share/nginx/html
DOCKER
	provider_build hugr-node-repository "$dir/image"
	namespace "$REPO_NS"
	ca_cert node-repo "hugr-node-repository.$REPO_NS.svc" "hugr-node-repository.$REPO_NS.svc.cluster.local"
	tls_secret "$REPO_NS" node-repo-tls node-repo >/dev/null
	k apply -f - >/dev/null <<YAML || fail "the repository's Deployment"
apiVersion: apps/v1
kind: Deployment
metadata: {name: hugr-node-repository, namespace: $REPO_NS}
spec:
  replicas: 1
  selector: {matchLabels: {app: hugr-node-repository}}
  template:
    metadata:
      labels: {app: hugr-node-repository}
      annotations: {platform.hugr.io/site: "$(cd "$dir/image/site" && find . -type f -exec shasum -a 256 {} + | sort | shasum -a 256 | cut -c1-16)"}
    spec:
      securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: nginx
          image: "$(img hugr-node-repository)"
          imagePullPolicy: $PULL
          ports: [{containerPort: 8443}]
          securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
          volumeMounts: [{name: tls, mountPath: /etc/repo-tls, readOnly: true}]
          readinessProbe: {tcpSocket: {port: 8443}}
      volumes: [{name: tls, secret: {secretName: node-repo-tls}}]
---
apiVersion: v1
kind: Service
metadata: {name: hugr-node-repository, namespace: $REPO_NS}
spec:
  selector: {app: hugr-node-repository}
  ports: [{port: 443, targetPort: 8443}]
YAML
	k -n "$REPO_NS" rollout status deploy/hugr-node-repository --timeout=300s >/dev/null || fail "the repository does not serve"
	HUGR_REPO_URL="https://hugr-node-repository.$REPO_NS.svc/repository"
	ok "hugr_node $NODE_EXT_VERSION at $HUGR_REPO_URL: the dist signed with a run key (dropped), verified, served"
}

# node_sources: the platform's sources (YAML list items at the given indentation) - duckdb's, hugr, and kista when the
# run has one
node_sources() {
	local pad="$1"
	printf '%s- {name: core}\n%s- {name: community}\n%s- {name: hugr, url: "%s"}\n' "$pad" "$pad" "$pad" "$HUGR_REPO_URL"
	[ -z "$KISTA_PREFIX" ] || printf '%s- {name: kista, url: "%s"}\n' "$pad" "$KISTA_PREFIX"
}
