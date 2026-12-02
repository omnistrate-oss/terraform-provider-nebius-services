// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

// Package provider implements the nebius-services Terraform provider.
package provider

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/omnistrate-oss/terraform-provider-nebius-services/internal/client"
)

// Environment variables that the provider reads when an argument is not set.
const (
	envAPIKey      = "NEBIUS_SERVICES_API_KEY"
	envEnvironment = "NEBIUS_SERVICES_ENVIRONMENT"
	envRegion      = "NEBIUS_SERVICES_REGION"
	envEndpoint    = "NEBIUS_SERVICES_ENDPOINT"
)

var _ provider.Provider = &nebiusServicesProvider{}

type nebiusServicesProvider struct {
	version string
	// pollInterval is the time between two describe calls while the provider waits.
	// Tests shorten it.
	pollInterval time.Duration
	// httpClient replaces the default HTTP client in tests.
	httpClient *http.Client
}

type providerModel struct {
	APIKey      types.String `tfsdk:"api_key"`
	Environment types.String `tfsdk:"environment"`
	Region      types.String `tfsdk:"region"`
	Endpoint    types.String `tfsdk:"endpoint"`
}

// providerData is passed to the resources.
type providerData struct {
	client       *client.Client
	region       string
	pollInterval time.Duration
}

// New returns a function that creates the provider.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &nebiusServicesProvider{version: version}
	}
}

func (p *nebiusServicesProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "nebius_services"
	resp.Version = p.version
}

func (p *nebiusServicesProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The nebius-services provider manages the managed databases of the Nebius services: " +
			"PostgreSQL, MySQL, Kafka, ClickHouse and Cassandra clusters. It calls the Omnistrate customer API, " +
			"the same API that the customer portal uses.",
		Attributes: map[string]schema.Attribute{
			"api_key": schema.StringAttribute{
				MarkdownDescription: "Omnistrate API key of the customer organization. It can also be set with the `" +
					envAPIKey + "` environment variable. The provider never writes it to the state.",
				Optional:  true,
				Sensitive: true,
			},
			"environment": schema.StringAttribute{
				MarkdownDescription: "Omnistrate environment type of the service plans: `Prod` or `Dev`. It can also " +
					"be set with the `" + envEnvironment + "` environment variable. The default is `Prod`.",
				Optional:   true,
				Validators: []validator.String{stringvalidator.OneOfCaseInsensitive("Prod", "Dev")},
			},
			"region": schema.StringAttribute{
				MarkdownDescription: "Default Nebius region of the resources that do not set `region`, such as " +
					"`eu-north1` or `us-central1`. It can also be set with the `" + envRegion + "` environment variable.",
				Optional: true,
			},
			"endpoint": schema.StringAttribute{
				MarkdownDescription: "Base URL of the Omnistrate API. It can also be set with the `" + envEndpoint +
					"` environment variable. The default is `" + client.DefaultEndpoint + "`.",
				Optional: true,
			},
		},
	}
}

func (p *nebiusServicesProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.APIKey.IsUnknown() || cfg.Environment.IsUnknown() || cfg.Endpoint.IsUnknown() {
		// The values are known only after apply. Terraform configures the provider again then.
		return
	}

	apiKey := stringOrEnv(cfg.APIKey, envAPIKey)
	if apiKey == "" {
		resp.Diagnostics.AddAttributeError(path.Root("api_key"), "Missing API key",
			"Set api_key in the provider block or the "+envAPIKey+" environment variable.")
		return
	}
	env := strings.ToUpper(stringOrEnv(cfg.Environment, envEnvironment))
	switch env {
	case "":
		env = "PROD"
	case "PROD", "DEV":
	default:
		resp.Diagnostics.AddAttributeError(path.Root("environment"), "Invalid environment",
			"The environment must be Prod or Dev, not "+env+".")
		return
	}

	c, err := client.New(client.Config{
		Endpoint:    stringOrEnv(cfg.Endpoint, envEndpoint),
		APIKey:      apiKey,
		Environment: env,
		UserAgent:   "terraform-provider-nebius-services/" + p.version,
		HTTPClient:  p.httpClient,
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create the API client", err.Error())
		return
	}
	data := &providerData{
		client:       c,
		region:       stringOrEnv(cfg.Region, envRegion),
		pollInterval: p.pollInterval,
	}
	resp.ResourceData = data
	resp.DataSourceData = data
}

func (p *nebiusServicesProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newResource(postgresService),
		newResource(mysqlService),
		newResource(kafkaService),
		newResource(clickhouseService),
		newResource(cassandraService),
	}
}

func (p *nebiusServicesProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

func stringOrEnv(v types.String, env string) string {
	if !v.IsNull() && !v.IsUnknown() && v.ValueString() != "" {
		return v.ValueString()
	}
	return os.Getenv(env)
}
