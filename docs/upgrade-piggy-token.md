# Upgrading to the piggy token

In proxy mode, `piggy-env` authenticates to Piggy Webhooks with a service account token.

| Version          | Token `piggy-env` sends                                      | Tokens `/secret` accepts                                     |
| ---------------- | ------------------------------------------------------------ | ------------------------------------------------------------ |
| 0.8.0 - 0.8.1    | Pod's default token (Kubernetes API audience)                | Kubernetes API audience                                      |
| 0.8.3 and later 0.8.x | `piggy` audience token, falls back to the default token | `piggy` audience; Kubernetes API audience unless `PIGGY_ACCEPT_LEGACY_TOKEN=false` |
| 0.9.x            | `piggy` audience token                                       | `piggy` audience only                                        |

A `piggy` audience token is rejected by the Kubernetes API, so a leaked token cannot be used as the pod's service account.

## Upgrade path

```text
< 0.8.0  ->  0.8.3+  ->  0.9.x
```

Do not skip 0.8.x. Pods created by a webhook older than 0.8.3 have no `piggy` token and fail on 0.9.x.

## What 0.8.3 adds to each proxy-mode pod

```yaml
volumes:
  - name: piggy-token
    projected:
      sources:
        - serviceAccountToken:
            audience: piggy
            expirationSeconds: 600
            path: token
containers:
  - volumeMounts:
      - name: piggy-token
        mountPath: /var/run/secrets/piggysec.com/serviceaccount
        readOnly: true
```

- Added to every container that runs `piggy-env`, including init containers.
- Not added in standalone mode; standalone pods do not call `/secret`.
- The kubelet refreshes the token before it expires.

## Steps

### 1. Upgrade to 0.8.3 or later 0.8.x

From a version older than 0.8.0, first complete the 0.8.0 requirements in the [README](../README.md#upgrading-proxy-deployments): add `PIGGY_ALLOWED_SA` to every secret.

```bash
helm -n piggy-webhooks upgrade piggy-webhooks piggysec/piggy-webhooks --version <0.8.x chart>
```

Existing pods keep working: `piggy-env` only calls `/secret` when a container starts, and the webhook still accepts their default token.

### 2. Recreate every proxy-mode pod

Only pods created after step 1 get the `piggy` token. Restart each workload:

```bash
kubectl -n <namespace> rollout restart deployment/<name>
```

A container restart is not enough; the pod must be recreated. Also recreate bare pods and CronJob/Job pods that run long.

### 3. Find pods still using the default token

Pods mutated by Piggy without the `piggy-token` volume:

```bash
kubectl get pods -A -o json | jq -r '
  .items[]
  | select(.metadata.annotations["piggysec.com/piggy-uid"] != null)
  | select(.metadata.annotations["piggysec.com/standalone"] != "true")
  | select([.spec.volumes[]?.name] | index("piggy-token") | not)
  | "\(.metadata.namespace)/\(.metadata.name)"'
```

Webhook log for each request that used the default token:

```bash
kubectl -n piggy-webhooks logs deployment/piggy-webhooks | grep "Legacy service account token accepted"
```

Both must be empty before step 4.

### 4. Reject default tokens on 0.8.x

```yaml
env:
  PIGGY_ACCEPT_LEGACY_TOKEN: "false"
```

This is the 0.9.x behaviour. To undo, remove the setting.

### 5. Upgrade to 0.9.x

`PIGGY_ACCEPT_LEGACY_TOKEN` is removed; only `piggy` audience tokens are accepted.

## Rolling back

| From       | To                 | Effect                                                                                                                                         | Action                                               |
| ---------- | ------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------- |
| 0.9.x      | 0.8.3+             | None. 0.8.3+ accepts both tokens.                                                                                                              | None                                                 |
| 0.8.3+     | 0.8.0 - 0.8.1      | Pods created by 0.8.3+ send the `piggy` token, which the old webhook rejects. Running containers are unaffected; restarted containers fail.     | Recreate proxy-mode pods after the rollback          |
| any        | -                  | `PIGGY_ACCEPT_LEGACY_TOKEN=false` makes pods created before 0.8.3 fail on container restart.                                                   | Remove the setting, or recreate the pods             |
