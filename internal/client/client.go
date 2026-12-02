// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

// Package client is a small client for the Omnistrate customer API. It signs in with
// an API key, finds the service plan and the customer's subscription to it, and
// creates, describes, modifies and deletes instances. It also runs custom workflows
// and lists and restores snapshots.
package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	v1 "github.com/omnistrate-oss/omnistrate-sdk-go/v1"
)

// DefaultEndpoint is the base URL of the Omnistrate API.
const DefaultEndpoint = "https://api.omnistrate.cloud"

// apiKeyEmail is the email that the sign-in call expects when the password is an API key.
const apiKeyEmail = "apikey@apikeys.invalid"

// cloudProvider is the cloud provider of every plan of the Nebius services.
const cloudProvider = "nebius"

// networkType is the Omnistrate network type of every instance. The plans control
// public exposure with their networkAccess parameter.
const networkType = "PUBLIC"

// Config holds the settings of a Client.
type Config struct {
	// Endpoint is the base URL of the Omnistrate API.
	Endpoint string
	// APIKey is an Omnistrate API key.
	APIKey string
	// Environment is the Omnistrate environment type, such as DEV or PROD.
	Environment string
	// UserAgent is sent with every request.
	UserAgent string
	// HTTPClient is used for every request. A client with a 60 second timeout is used when it is nil.
	HTTPClient *http.Client
}

// Client calls the Omnistrate customer API.
type Client struct {
	api         *v1.APIClient
	apiKey      string
	environment string

	tokenMu sync.Mutex
	token   string

	offeringMu sync.Mutex
	offerings  map[string]*Offering

	subscriptionMu sync.Mutex
	subscriptions  map[string]string
}

// Offering identifies a service plan and the resource of the plan that the provider manages.
type Offering struct {
	ServiceID           string
	ServiceName         string
	ServiceProviderID   string
	ServiceKey          string
	ServiceAPIVersion   string
	EnvironmentKey      string
	ServiceModelKey     string
	ProductTierID       string
	ProductTierKey      string
	ProductTierName     string
	ResourceKey         string
	ResourceID          string
	Regions             []string
	ServiceEnvironment  string
	AutoApproveRequests bool
}

// Endpoint is a named network endpoint of an instance.
type Endpoint struct {
	Host  string
	Ports []int64
}

// Instance is the part of an instance description that the provider uses.
type Instance struct {
	ID             string
	Status         string
	Region         string
	SubscriptionID string
	ResourceID     string
	LastModifiedAt string
	// Params holds the instance's parameters and outputs, as returned in result_params.
	Params map[string]any
	// Endpoints holds the endpoints of the managed resource by name, such as writer or bootstrap.
	Endpoints map[string]Endpoint
	// Nodes holds the IDs of the pods of the managed resource.
	Nodes []string
	// Workflows maps the upper-case verb of each custom workflow to its ID.
	Workflows map[string]string
}

// NotFoundError reports that an instance or another object does not exist.
type NotFoundError struct {
	What string
}

func (e *NotFoundError) Error() string { return e.What + " not found" }

// IsNotFound reports whether err is a NotFoundError.
func IsNotFound(err error) bool {
	var nf *NotFoundError
	return errors.As(err, &nf)
}

// New returns a Client. It does not call the API; the first request signs in.
func New(cfg Config) (*Client, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("an API key is required")
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = DefaultEndpoint
	}
	if cfg.Environment == "" {
		cfg.Environment = "PROD"
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	conf := v1.NewConfiguration()
	conf.Servers = v1.ServerConfigurations{{URL: strings.TrimSuffix(cfg.Endpoint, "/")}}
	conf.HTTPClient = hc
	if cfg.UserAgent != "" {
		conf.UserAgent = cfg.UserAgent
	}
	return &Client{
		api:           v1.NewAPIClient(conf),
		apiKey:        cfg.APIKey,
		environment:   strings.ToUpper(cfg.Environment),
		offerings:     map[string]*Offering{},
		subscriptions: map[string]string{},
	}, nil
}

// Environment returns the Omnistrate environment type that the client uses.
func (c *Client) Environment() string { return c.environment }

// SignIn exchanges the API key for a token. Other methods call it when they need a token.
func (c *Client) SignIn(ctx context.Context) error {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	return c.signInLocked(ctx)
}

func (c *Client) signInLocked(ctx context.Context) error {
	req := v1.NewSigninRequest(apiKeyEmail)
	req.SetPassword(c.apiKey)
	res, httpRes, err := c.api.SigninApiAPI.SigninApiSignin(ctx).SigninRequest(*req).Execute()
	if err != nil {
		return fmt.Errorf("signing in with the API key: %w", apiError(httpRes, err))
	}
	c.token = res.JwtToken
	return nil
}

// authCtx returns a context that carries the current token, signing in first when needed.
func (c *Client) authCtx(ctx context.Context) (context.Context, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.token == "" {
		if err := c.signInLocked(ctx); err != nil {
			return nil, err
		}
	}
	return context.WithValue(ctx, v1.ContextAccessToken, c.token), nil
}

// refreshToken signs in again when the token in use has been rejected.
func (c *Client) refreshToken(ctx context.Context, rejected context.Context) error {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if tok, _ := rejected.Value(v1.ContextAccessToken).(string); tok != c.token {
		return nil
	}
	return c.signInLocked(ctx)
}

// call runs fn with an authenticated context. It signs in again and retries once when
// the API answers 401.
func (c *Client) call(ctx context.Context, fn func(actx context.Context) (*http.Response, error)) error {
	actx, err := c.authCtx(ctx)
	if err != nil {
		return err
	}
	httpRes, err := fn(actx)
	if err != nil && httpRes != nil && httpRes.StatusCode == http.StatusUnauthorized {
		if rerr := c.refreshToken(ctx, actx); rerr != nil {
			return rerr
		}
		if actx, err = c.authCtx(ctx); err != nil {
			return err
		}
		httpRes, err = fn(actx)
	}
	if err != nil {
		return apiError(httpRes, err)
	}
	return nil
}

// APIError is an error answer of the Omnistrate API.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Omnistrate API returned HTTP %d: %s", e.StatusCode, e.Message)
}

// apiError turns an SDK error into an APIError that carries the message of the response body.
func apiError(httpRes *http.Response, err error) error {
	if err == nil {
		return nil
	}
	if httpRes == nil {
		return err
	}
	if httpRes.StatusCode < 300 {
		return fmt.Errorf("cannot decode the API response: %w", err)
	}
	msg := err.Error()
	var gerr *v1.GenericOpenAPIError
	if errors.As(err, &gerr) && len(gerr.Body()) > 0 {
		msg = strings.TrimSpace(string(gerr.Body()))
	}
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	return &APIError{StatusCode: httpRes.StatusCode, Message: msg}
}

func isStatus(err error, code int) bool {
	var aerr *APIError
	return errors.As(err, &aerr) && aerr.StatusCode == code
}

// FindOffering returns the plan with the given name in the client's environment. The
// result is cached.
func (c *Client) FindOffering(ctx context.Context, planName string) (*Offering, error) {
	c.offeringMu.Lock()
	defer c.offeringMu.Unlock()
	if o, ok := c.offerings[planName]; ok {
		return o, nil
	}
	var res *v1.ListServiceOfferingsResult
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		res, httpRes, err = c.api.ServiceOfferingApiAPI.ServiceOfferingApiListServiceOffering(actx).EnvironmentType(c.environment).Execute()
		return httpRes, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing the service plans: %w", err)
	}
	for _, svc := range res.Services {
		for _, off := range svc.Offerings {
			if off.ProductTierName != planName {
				continue
			}
			o := &Offering{
				ServiceID:          svc.ServiceId,
				ServiceName:        svc.ServiceName,
				ServiceProviderID:  svc.ServiceProviderId,
				ServiceKey:         svc.ServiceURLKey,
				ServiceAPIVersion:  off.ServiceAPIVersion,
				EnvironmentKey:     off.ServiceEnvironmentURLKey,
				ServiceModelKey:    off.ServiceModelURLKey,
				ProductTierID:      off.ProductTierID,
				ProductTierKey:     off.ProductTierURLKey,
				ProductTierName:    off.ProductTierName,
				Regions:            off.NebiusRegions,
				ServiceEnvironment: off.ServiceEnvironmentID,
			}
			o.AutoApproveRequests = off.AutoApproveSubscription
			for _, r := range off.ResourceParameters {
				if r.IsDeprecated {
					continue
				}
				o.ResourceKey = r.UrlKey
				o.ResourceID = r.ResourceId
				break
			}
			if o.ResourceKey == "" {
				return nil, fmt.Errorf("the plan %q has no resource", planName)
			}
			c.offerings[planName] = o
			return o, nil
		}
	}
	return nil, fmt.Errorf("the plan %q is not available in the %s environment; check the provider's api_key and environment", planName, c.environment)
}

// EnsureSubscription returns the ID of an active subscription to the plan, and subscribes
// when the customer has none. The result is cached.
func (c *Client) EnsureSubscription(ctx context.Context, o *Offering) (string, error) {
	c.subscriptionMu.Lock()
	defer c.subscriptionMu.Unlock()
	if id, ok := c.subscriptions[o.ProductTierID]; ok {
		return id, nil
	}
	id, err := c.findSubscription(ctx, o)
	if err != nil {
		return "", err
	}
	if id == "" {
		req := v1.NewCreateSubscriptionRequest2(o.ProductTierID, o.ServiceID)
		err = c.call(ctx, func(actx context.Context) (*http.Response, error) {
			var httpRes *http.Response
			var err error
			id, httpRes, err = c.api.SubscriptionApiAPI.SubscriptionApiCreateSubscription(actx).CreateSubscriptionRequest2(*req).Execute()
			return httpRes, err
		})
		if err != nil {
			return "", fmt.Errorf("subscribing to the plan %q: %w", o.ProductTierName, err)
		}
		id = strings.Trim(strings.TrimSpace(id), `"`)
	}
	c.subscriptions[o.ProductTierID] = id
	return id, nil
}

func (c *Client) findSubscription(ctx context.Context, o *Offering) (string, error) {
	var res *v1.ListSubscriptionsResult
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		res, httpRes, err = c.api.SubscriptionApiAPI.SubscriptionApiListSubscriptions(actx).ServiceId(o.ServiceID).EnvironmentType(c.environment).Execute()
		return httpRes, err
	})
	if err != nil {
		return "", fmt.Errorf("listing the subscriptions: %w", err)
	}
	best := ""
	for _, s := range res.Subscriptions {
		if s.ProductTierId != o.ProductTierID || !strings.EqualFold(s.Status, "ACTIVE") {
			continue
		}
		if s.GetDefaultSubscription() {
			return s.Id, nil
		}
		if best == "" {
			best = s.Id
		}
	}
	return best, nil
}

// FindInstanceSubscription returns the subscription of an instance, for import.
func (c *Client) FindInstanceSubscription(ctx context.Context, id string) (string, error) {
	var res *v1.ListAllResourceInstancesResult
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		res, httpRes, err = c.api.ResourceInstanceApiAPI.ResourceInstanceApiListAllResourceInstances(actx).EnvironmentType(c.environment).Execute()
		return httpRes, err
	})
	if err != nil {
		return "", fmt.Errorf("listing the instances: %w", err)
	}
	for _, ri := range res.ResourceInstances {
		if ri.GetId() == id {
			return ri.GetSubscriptionId(), nil
		}
	}
	return "", &NotFoundError{What: "instance " + id}
}

// CreateInstance creates an instance and returns its ID.
func (c *Client) CreateInstance(ctx context.Context, o *Offering, subscriptionID, region string, params map[string]any) (string, error) {
	body := v1.NewCreateResourceInstanceRequest2()
	body.SetCloudProvider(cloudProvider)
	body.SetRegion(region)
	body.SetNetworkType(networkType)
	body.SetRequestParams(params)
	var res *v1.CreateServicesOrchestrationResponseBody
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		res, httpRes, err = c.api.ResourceInstanceApiAPI.ResourceInstanceApiCreateResourceInstance(actx,
			o.ServiceProviderID, o.ServiceKey, o.ServiceAPIVersion, o.EnvironmentKey, o.ServiceModelKey, o.ProductTierKey, o.ResourceKey).
			SubscriptionId(subscriptionID).CreateResourceInstanceRequest2(*body).Execute()
		return httpRes, err
	})
	if err != nil {
		return "", fmt.Errorf("creating the instance: %w", err)
	}
	if res.GetId() == "" {
		return "", errors.New("creating the instance: the API returned no instance ID")
	}
	return res.GetId(), nil
}

// DescribeInstance returns an instance. It returns a NotFoundError when the instance does not exist.
func (c *Client) DescribeInstance(ctx context.Context, o *Offering, subscriptionID, id string) (*Instance, error) {
	var res *v1.DescribeResourceInstanceResult
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		req := c.api.ResourceInstanceApiAPI.ResourceInstanceApiDescribeResourceInstance(actx,
			o.ServiceProviderID, o.ServiceKey, o.ServiceAPIVersion, o.EnvironmentKey, o.ServiceModelKey, o.ProductTierKey, o.ResourceKey, id)
		if subscriptionID != "" {
			req = req.SubscriptionId(subscriptionID)
		}
		res, httpRes, err = req.Execute()
		return httpRes, err
	})
	if err != nil {
		if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusGone) {
			return nil, &NotFoundError{What: "instance " + id}
		}
		return nil, fmt.Errorf("describing the instance %s: %w", id, err)
	}
	return toInstance(res, o.ResourceID), nil
}

func toInstance(res *v1.DescribeResourceInstanceResult, resourceID string) *Instance {
	inst := &Instance{
		ID:             res.GetId(),
		Status:         res.GetStatus(),
		Region:         res.GetRegion(),
		SubscriptionID: res.GetSubscriptionId(),
		ResourceID:     res.GetResourceID(),
		LastModifiedAt: res.GetLastModifiedAt(),
		Params:         map[string]any{},
		Endpoints:      map[string]Endpoint{},
		Workflows:      map[string]string{},
	}
	if m, ok := res.ResultParams.(map[string]any); ok {
		inst.Params = m
	}
	if res.DetailedNetworkTopology != nil {
		for key, topo := range *res.DetailedNetworkTopology {
			if key != resourceID && (resourceID != "" || !topo.Main) {
				continue
			}
			if topo.ClusterEndpoint != "" {
				inst.Endpoints["cluster"] = Endpoint{Host: topo.ClusterEndpoint, Ports: topo.ClusterPorts}
			}
			if topo.AdditionalEndpoints != nil {
				for name, ep := range *topo.AdditionalEndpoints {
					if ep.GetEndpoint() == "" {
						continue
					}
					inst.Endpoints[name] = Endpoint{Host: ep.GetEndpoint(), Ports: ep.OpenPorts}
				}
			}
			for _, n := range topo.Nodes {
				inst.Nodes = append(inst.Nodes, n.GetId())
			}
		}
	}
	for _, op := range res.SupportedOperations {
		if op.Source == "CUSTOM_WORKFLOW" && op.GetId() != "" && op.Verb != "" {
			inst.Workflows[strings.ToUpper(op.Verb)] = op.GetId()
		}
	}
	return inst
}

// UpdateInstance modifies the parameters of an instance.
func (c *Client) UpdateInstance(ctx context.Context, o *Offering, subscriptionID, id string, params map[string]any) error {
	body := v1.NewUpdateResourceInstanceRequest2()
	body.SetRequestParams(params)
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		return c.api.ResourceInstanceApiAPI.ResourceInstanceApiUpdateResourceInstance(actx,
			o.ServiceProviderID, o.ServiceKey, o.ServiceAPIVersion, o.EnvironmentKey, o.ServiceModelKey, o.ProductTierKey, o.ResourceKey, id).
			SubscriptionId(subscriptionID).UpdateResourceInstanceRequest2(*body).Execute()
	})
	if err != nil {
		return fmt.Errorf("modifying the instance %s: %w", id, err)
	}
	return nil
}

// DeleteInstance deletes an instance. It returns nil when the instance does not exist.
func (c *Client) DeleteInstance(ctx context.Context, o *Offering, subscriptionID, id string) error {
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		return c.api.ResourceInstanceApiAPI.ResourceInstanceApiDeleteResourceInstance(actx,
			o.ServiceProviderID, o.ServiceKey, o.ServiceAPIVersion, o.EnvironmentKey, o.ServiceModelKey, o.ProductTierKey, o.ResourceKey, id).
			SubscriptionId(subscriptionID).Execute()
	})
	if err != nil {
		if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusGone) {
			return nil
		}
		return fmt.Errorf("deleting the instance %s: %w", id, err)
	}
	return nil
}

// ExecuteWorkflow starts a custom workflow of an instance by its verb and returns the
// workflow execution ID. The customer API does not return the workflow's outputs.
func (c *Client) ExecuteWorkflow(ctx context.Context, o *Offering, subscriptionID string, inst *Instance, verb string, params map[string]any) (string, error) {
	wfID, ok := inst.Workflows[strings.ToUpper(verb)]
	if !ok {
		return "", fmt.Errorf("the instance %s has no %s workflow", inst.ID, verb)
	}
	body := v1.NewResourceInstanceCustomWorkflowRequest2()
	body.SetRequestParams(params)
	var res *v1.ResourceInstanceCustomWorkflowResult
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		res, httpRes, err = c.api.ResourceInstanceApiAPI.ResourceInstanceApiResourceInstanceCustomWorkflow(actx,
			o.ServiceProviderID, o.ServiceKey, o.ServiceAPIVersion, o.EnvironmentKey, o.ServiceModelKey, o.ProductTierKey, o.ResourceKey, inst.ID, wfID).
			SubscriptionId(subscriptionID).ResourceInstanceCustomWorkflowRequest2(*body).Execute()
		return httpRes, err
	})
	if err != nil {
		return "", fmt.Errorf("running the %s workflow of the instance %s: %w", verb, inst.ID, err)
	}
	return res.WorkflowExecutionId, nil
}

// Snapshot is a snapshot of an instance.
type Snapshot struct {
	ID        string
	Status    string
	CreatedAt string
}

// ListSnapshots lists the snapshots of an instance.
func (c *Client) ListSnapshots(ctx context.Context, o *Offering, subscriptionID, id string) ([]Snapshot, error) {
	var res *v1.ListResourceInstanceSnapshotsResult
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		res, httpRes, err = c.api.ResourceInstanceApiAPI.ResourceInstanceApiListResourceInstanceSnapshots(actx,
			o.ServiceProviderID, o.ServiceKey, o.ServiceAPIVersion, o.EnvironmentKey, o.ServiceModelKey, o.ProductTierKey, o.ResourceKey, id).
			SubscriptionId(subscriptionID).Execute()
		return httpRes, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing the snapshots of the instance %s: %w", id, err)
	}
	var out []Snapshot
	for _, s := range res.Snapshots {
		out = append(out, Snapshot{ID: s.GetSnapshotId(), Status: s.GetStatus(), CreatedAt: s.GetCreatedTime()})
	}
	return out, nil
}

// RestoreSnapshot creates a new instance from a snapshot and returns the new instance's ID.
func (c *Client) RestoreSnapshot(ctx context.Context, o *Offering, subscriptionID, snapshotID string) (string, error) {
	body := v1.NewRestoreResourceInstanceFromSnapshotRequest2()
	body.SetNetworkType(networkType)
	var res *v1.CreateServicesOrchestrationResponseBody
	err := c.call(ctx, func(actx context.Context) (*http.Response, error) {
		var httpRes *http.Response
		var err error
		res, httpRes, err = c.api.ResourceInstanceApiAPI.ResourceInstanceApiRestoreResourceInstanceFromSnapshot(actx,
			o.ServiceProviderID, o.ServiceKey, o.ServiceAPIVersion, o.EnvironmentKey, o.ServiceModelKey, o.ProductTierKey, o.ResourceKey, snapshotID).
			SubscriptionId(subscriptionID).RestoreResourceInstanceFromSnapshotRequest2(*body).Execute()
		return httpRes, err
	})
	if err != nil {
		return "", fmt.Errorf("restoring the snapshot %s: %w", snapshotID, err)
	}
	return res.GetId(), nil
}
