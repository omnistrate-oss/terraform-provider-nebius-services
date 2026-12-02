#!/usr/bin/env bash
# Generates docs/ with tfplugindocs.
#
# tfplugindocs derives the documentation file names from the provider name, which has to
# be nebius_services to match the resource types. Terraform rejects nebius_services as a
# provider local name, so tfplugindocs cannot export the schema itself. This script
# exports it with the local name nebius-services and hands it to tfplugindocs.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

(cd "$root" && go build -o "$work/bin/terraform-provider-nebius-services" .)
cat > "$work/dev.tfrc" <<EOF
provider_installation {
  dev_overrides {
    "omnistrate-oss/nebius-services" = "$work/bin"
  }
  direct {}
}
EOF
mkdir "$work/cfg"
cat > "$work/cfg/main.tf" <<'EOF'
terraform {
  required_providers {
    nebius-services = {
      source = "omnistrate-oss/nebius-services"
    }
  }
}
EOF
(cd "$work/cfg" && TF_CLI_CONFIG_FILE="$work/dev.tfrc" terraform providers schema -json) |
  jq '{format_version: .format_version, provider_schemas: {nebius_services: .provider_schemas["registry.terraform.io/omnistrate-oss/nebius-services"]}}' \
    >"$work/schema.json"

cd "$root/tools"
go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs generate \
  --provider-dir .. \
  --provider-name nebius_services \
  --rendered-provider-name nebius-services \
  --providers-schema "$work/schema.json"
