// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build generate

package tools

import (
	_ "github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs"
)

// Format the Terraform examples that the documentation includes.
//go:generate terraform fmt -recursive ../examples/

// Generate the documentation under docs/.
//go:generate ./generate-docs.sh
