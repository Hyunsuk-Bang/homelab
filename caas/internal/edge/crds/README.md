Gateway API v1.6.3 standard-channel CRDs (GatewayClass, Gateway, HTTPRoute), copied unchanged from
https://github.com/kubernetes-sigs/gateway-api/tree/v1.6.3/config/crd/standard (Apache-2.0).

The edge installs them into a tenant only when they are missing; it never upgrades or deletes
them. Keep the version in step with the management cluster's Gateway API CRDs.
