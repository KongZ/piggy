# Hardening Piggy

Recommended settings for running Piggy in a shared cluster.

  - [Webhook settings](#webhook-settings)
  - [Secret contents](#secret-contents)
  - [IAM policy](#iam-policy)
  - [Kubernetes RBAC](#kubernetes-rbac)
  - [Restricting pod annotations](#restricting-pod-annotations)
  - [Proxy TLS verification](#proxy-tls-verification)
  - [Known limitations](#known-limitations)

## Webhook settings

Helm values:

```yaml
replicaCount: 2          # the webhook is on the pod creation path
maxUnavailable: 1
debug: false
mutate:
  podsFailurePolicy: Fail
  certificate:
    certManager:
      enabled: true      # rotated certificate instead of a 10-year generated one
env:
  PIGGY_ENFORCE_SERVICE_ACCOUNT: "true"
  PIGGY_ALLOW_CROSS_NAMESPACE_IMAGE_PULL_SECRET: "false"
  PIGGY_ACCEPT_LEGACY_TOKEN: "false"         # after all pods use the piggy token
  PIGGY_ENFORCE_INTEGRITY: "strict"          # minimum for all pods; see below
  PIGGY_SKIP_VERIFY_TLS: "false"            # see Proxy TLS verification
  PIGGY_ADDRESS: "https://piggy-webhooks.piggy-webhooks.svc.cluster.local"
  PIGGY_DEFAULT_SECRET_NAME_PREFIX: "piggy/" # matches the IAM policy below
```

| Setting                                         | Recommended   | Effect                                                                                                                                              |
| ----------------------------------------------- | ------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| `PIGGY_ENFORCE_SERVICE_ACCOUNT`                 | `true`        | Secrets without `PIGGY_ALLOWED_SA` are refused. Pods cannot turn this off.                                                                          |
| `PIGGY_ALLOW_CROSS_NAMESPACE_IMAGE_PULL_SECRET` | `false`       | Ignores `image-pull-secret-namespace` when it names another namespace.                                                                              |
| `PIGGY_ENFORCE_INTEGRITY`                       | `strict`      | Secrets only for the admitted command, only while the container starts. Use `true` if workloads run `piggy-env` later, e.g. through `kubectl exec`. |
| `PIGGY_ACCEPT_LEGACY_TOKEN`                     | `false`       | Only `piggy` audience tokens are accepted. See [Upgrading to the piggy token](upgrade-piggy-token.md).                                              |
| `PIGGY_SKIP_VERIFY_TLS`                         | `false`       | Default for injected pods; pods can still override by annotation.                                                                                   |
| `PIGGY_DEFAULT_SECRET_NAME_PREFIX`              | e.g. `piggy/` | Default secret name becomes `piggy/<namespace>/<service-account>`.                                                                                  |

Use proxy mode. Do not use `piggysec.com/standalone: "true"`: it gives the workload's own IAM role direct access to Secrets Manager or SSM.

## Secret contents

  - Add `PIGGY_ALLOWED_SA` to every Secrets Manager secret and SSM path, as a comma-separated list of `<namespace>:<service-account>`.
  - Give each workload its own service account. Every pod using that service account can read the secret.
  - SSM: only `<path>/PIGGY_ALLOWED_SA` is used as the allowlist. `PIGGY_ALLOWED_SA` parameters in nested paths are ignored, and the first-level allowlist grants every nested parameter.

```json
{
  "PIGGY_ALLOWED_SA": "payments:payments-api,payments:payments-worker",
  "DB_PASSWORD": "..."
}
```

## IAM policy

Scope the webhook role to the secret name prefix instead of `"Resource": "*"`.

Secrets Manager (secret ARNs end with a random 6-character suffix, which `*` covers):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "ReadPiggySecrets",
      "Effect": "Allow",
      "Action": "secretsmanager:GetSecretValue",
      "Resource": "arn:aws:secretsmanager:ap-southeast-1:111122223333:secret:piggy/*"
    }
  ]
}
```

Alternative when secret names cannot share a prefix: tag secrets with `piggy=enabled` and match the tag.

```json
{
  "Effect": "Allow",
  "Action": "secretsmanager:GetSecretValue",
  "Resource": "*",
  "Condition": {
    "StringEquals": { "aws:ResourceTag/piggy": "enabled" }
  }
}
```

SSM Parameter Store. List both the path and its children:

```json
{
  "Effect": "Allow",
  "Action": "ssm:GetParametersByPath",
  "Resource": [
    "arn:aws:ssm:ap-southeast-1:111122223333:parameter/piggy",
    "arn:aws:ssm:ap-southeast-1:111122223333:parameter/piggy/*"
  ]
}
```

Customer-managed KMS keys. Limit decryption to calls made through Secrets Manager and SSM:

```json
{
  "Effect": "Allow",
  "Action": "kms:Decrypt",
  "Resource": "arn:aws:kms:ap-southeast-1:111122223333:key/<key-id>",
  "Condition": {
    "StringEquals": {
      "kms:ViaService": [
        "secretsmanager.ap-southeast-1.amazonaws.com",
        "ssm.ap-southeast-1.amazonaws.com"
      ]
    }
  }
}
```

Private ECR images (only needed for containers without `command`):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"],
      "Resource": "arn:aws:ecr:ap-southeast-1:111122223333:repository/*"
    },
    {
      "Effect": "Allow",
      "Action": "ecr:GetAuthorizationToken",
      "Resource": "*"
    }
  ]
}
```

## Kubernetes RBAC

What each permission is used for:

| Permission            | Used for                                                                                 |
| --------------------- | ---------------------------------------------------------------------------------------- |
| `tokenreviews` create | Authenticating `/secret` callers. Cluster-scoped.                                        |
| `pods` get            | Matching the caller to its pod and reading its annotations.                              |
| `secrets` get         | `piggy:` values in `secretKeyRef` / `envFrom.secretRef`; image pull secrets.             |
| `configmaps` get      | `piggy:` values in `configMapKeyRef` / `envFrom.configMapRef`.                           |
| `serviceaccounts` get | Image pull secrets attached to the pod's service account (containers without `command`). |

The chart binds all of these cluster-wide. To limit namespaced permissions to the namespaces that use Piggy, set `serviceAccount.create: false` and manage RBAC yourself:

```yaml
# values.yaml
serviceAccount:
  create: false
  name: piggy-webhooks
```

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: piggy-webhooks
  namespace: piggy-webhooks
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::111122223333:role/piggy-webhooks
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: piggy-webhooks-tokenreview
rules:
  - apiGroups: ["authentication.k8s.io"]
    resources: ["tokenreviews"]
    verbs: ["create"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: piggy-webhooks-tokenreview
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: piggy-webhooks-tokenreview
subjects:
  - kind: ServiceAccount
    name: piggy-webhooks
    namespace: piggy-webhooks
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: piggy-webhooks-namespace
rules:
  - apiGroups: [""]
    resources: ["pods", "secrets", "configmaps", "serviceaccounts"]
    verbs: ["get"]
---
# One RoleBinding per namespace that uses Piggy
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: piggy-webhooks
  namespace: payments
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: piggy-webhooks-namespace
subjects:
  - kind: ServiceAccount
    name: piggy-webhooks
    namespace: piggy-webhooks
```

Drop `secrets` from `piggy-webhooks-namespace` only if no Piggy workload keeps `piggy:` values in Kubernetes Secrets and no Piggy pod uses `imagePullSecrets` (on the pod or its service account) for a container without `command`.

## Restricting pod annotations

Pod annotations select the secret, the proxy address and TLS behaviour, and anyone who can create pods can set them. A `ValidatingAdmissionPolicy` (Kubernetes 1.30+) limits them. Adapt the naming rules to your convention.

```yaml
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: piggy-annotations
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - apiGroups: [""]
        apiVersions: ["v1"]
        operations: ["CREATE", "UPDATE"]
        resources: ["pods"]
  matchConditions:
    - name: has-annotations
      expression: has(object.metadata.annotations)
  validations:
    - expression: >-
        !('piggysec.com/aws-secret-name' in object.metadata.annotations) ||
        object.metadata.annotations['piggysec.com/aws-secret-name'].startsWith('piggy/' + request.namespace + '/')
      message: piggysec.com/aws-secret-name must start with piggy/<namespace>/
    - expression: >-
        !('piggysec.com/aws-ssm-parameter-path' in object.metadata.annotations) ||
        object.metadata.annotations['piggysec.com/aws-ssm-parameter-path'] == '/piggy/' + request.namespace ||
        object.metadata.annotations['piggysec.com/aws-ssm-parameter-path'].startsWith('/piggy/' + request.namespace + '/')
      message: piggysec.com/aws-ssm-parameter-path must be under /piggy/<namespace>
    - expression: >-
        !('piggysec.com/piggy-address' in object.metadata.annotations) ||
        object.metadata.annotations['piggysec.com/piggy-address'] == 'https://piggy-webhooks.piggy-webhooks.svc.cluster.local'
      message: piggysec.com/piggy-address must point to the cluster's piggy-webhooks
    - expression: >-
        !('piggysec.com/image-pull-secret-namespace' in object.metadata.annotations) ||
        object.metadata.annotations['piggysec.com/image-pull-secret-namespace'] == request.namespace
      message: piggysec.com/image-pull-secret-namespace must be the pod namespace
    - expression: >-
        ['piggysec.com/piggy-skip-verify-tls', 'piggysec.com/image-skip-verify-registry', 'piggysec.com/standalone',
         'piggysec.com/piggy-psp-allow-privilege-escalation'].all(k,
          !(k in object.metadata.annotations) ||
          object.metadata.annotations[k] in ['false', 'False', 'FALSE', 'f', 'F', '0'])
      message: Piggy TLS skip, standalone and privilege escalation annotations must be false
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: piggy-annotations
spec:
  policyName: piggy-annotations
  validationActions: ["Audit"] # change to ["Deny"] once audit logs show no violations
```

  - Pods are created by controllers, so `Warn` messages are not shown to users. Start with `Audit` and check the API server audit log.
  - Exclude namespaces that legitimately need an exception with `matchResources.namespaceSelector` on the binding.

## Proxy TLS verification

`piggy-env` skips certificate verification unless `PIGGY_SKIP_VERIFY_TLS=false`. To verify:

1. Issue the webhook certificate from a CA you control (cert-manager), with a SAN matching `PIGGY_ADDRESS`.
2. Set `PIGGY_SKIP_VERIFY_TLS: "false"` in the webhook `env`, so injected pods verify by default.
3. Add the CA to each workload. The webhook does not inject it.

```yaml
env:
  - name: PIGGY_CA_CERT
    valueFrom:
      configMapKeyRef:
        name: piggy-ca   # e.g. distributed by trust-manager
        key: ca.crt
```

Without `PIGGY_CA_CERT`, `piggy-env` uses the system roots in its image.

## Known limitations

  - **Token audience**: while `PIGGY_ACCEPT_LEGACY_TOKEN` is `true`, pods created before 0.8.3 send their default service account token, which is valid for the Kubernetes API. Whoever terminates the proxy TLS connection can use it as that service account. The `piggy` audience token is rejected by the Kubernetes API.
  - **`/mutate` is reachable by any pod**: `/mutate` and `/secret` share one listener, and EKS does not let the API server present a client certificate. Set `PIGGY_ALLOW_CROSS_NAMESPACE_IMAGE_PULL_SECRET=false`; the remaining exposure is learning whether a Secret or ConfigMap name exists.
  - **Command integrity**: the signature is a SHA-256 of the container command, stored in the `piggysec.com/piggy-uid` annotation. Code in the pod can rebuild the request. With `true`, it can do so at any time; with `strict`, only during the container's startup window.
  - **Secrets in the process environment**: resolved secrets are environment variables of the application process. Any code execution in the container can read them from `/proc/<pid>/environ`.
