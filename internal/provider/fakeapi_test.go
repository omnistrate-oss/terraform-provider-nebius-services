// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakeAPIKey = "test-api-key"

// fakePlan describes a plan that the fake API offers.
type fakePlan struct {
	service, plan, resourceKey, resourceID string
	endpoints                              map[string][]int64
	outputs                                func(id, host string, params map[string]any) map[string]any
}

var fakePlans = []fakePlan{
	{service: "Postgres", plan: "Postgres Hosted", resourceKey: "cnpg", resourceID: "r-pg",
		endpoints: map[string][]int64{"writer": {5432}, "reader": {5432}, "pooledWriter": {5432}, "pooledReader": {5432}}},
	{service: "MySQL", plan: "MySQL Hosted", resourceKey: "pxc", resourceID: "r-my",
		endpoints: map[string][]int64{"writer": {3306}, "reader": {3306}}},
	{service: "Kafka", plan: "Kafka Hosted", resourceKey: "kafka", resourceID: "r-kf",
		endpoints: map[string][]int64{"bootstrap": {9094}},
		outputs: func(_, host string, _ map[string]any) map[string]any {
			return map[string]any{
				"adminUsername":    "admin",
				"bootstrapServers": host + ":9094",
				"clusterId":        "$tasks.readkafka.resource.status.clusterId",
				"clusterCaCert":    "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
			}
		}},
	{service: "ClickHouse", plan: "ClickHouse Hosted", resourceKey: "clickHouse", resourceID: "r-ch",
		endpoints: map[string][]int64{"clickhouse": {8443, 9440}},
		outputs: func(_, host string, _ map[string]any) map[string]any {
			return map[string]any{"adminUsername": "admin", "httpsEndpoint": "https://" + host + ":8443", "nativeEndpoint": host + ":9440"}
		}},
	{service: "Cassandra", plan: "Cassandra Hosted", resourceKey: "cassandra", resourceID: "r-cs",
		endpoints: map[string][]int64{"cql": {9042}},
		outputs: func(_, host string, _ map[string]any) map[string]any {
			return map[string]any{"adminUsername": "admin", "contactPoint": host, "localDatacenter": "dc1"}
		}},
}

// notReturned lists the parameters that the plans do not export.
var notReturned = map[string]bool{
	"rootPassword": true, "appPassword": true, "adminPassword": true,
}

type fakeInstance struct {
	id, plan, region, sub, status string
	params                        map[string]any
	modified                      time.Time
	pendingPolls                  int
	deleted                       bool
}

// fakeAPI is an in-memory Omnistrate customer API for unit tests.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	instances map[string]*fakeInstance
	subs      map[string]string // plan name to subscription ID
	seq       int
	// creates and updates record the request parameters, in order.
	creates []map[string]any
	updates []map[string]any
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t, instances: map[string]*fakeInstance{}, subs: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) planByTier(tier string) *fakePlan {
	for i := range fakePlans {
		if tierKey(fakePlans[i].plan) == tier {
			return &fakePlans[i]
		}
	}
	return nil
}

func tierKey(plan string) string { return strings.ToLower(strings.ReplaceAll(plan, " ", "-")) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/2022-09-01-00")
	if p == "/signin" {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["email"] != "apikey@apikeys.invalid" || body["password"] != fakeAPIKey {
			writeJSON(w, 401, map[string]string{"message": "invalid credentials"})
			return
		}
		writeJSON(w, 200, map[string]string{"jwtToken": "token"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer token" {
		writeJSON(w, 401, map[string]string{"message": "unauthorized"})
		return
	}
	switch {
	case p == "/service-offering":
		f.serviceOfferings(w)
	case p == "/subscription" && r.Method == http.MethodGet:
		f.listSubscriptions(w)
	case p == "/subscription" && r.Method == http.MethodPost:
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.seq++
		id := fmt.Sprintf("sub-%d", f.seq)
		for _, pl := range fakePlans {
			if "pt-"+tierKey(pl.plan) == body["productTierId"] {
				f.subs[pl.plan] = id
			}
		}
		writeJSON(w, 200, id)
	case p == "/resource-instance" && r.Method == http.MethodGet:
		list := []map[string]any{}
		for _, in := range f.instances {
			if !in.deleted {
				list = append(list, map[string]any{"id": in.id, "subscriptionId": in.sub, "status": in.status})
			}
		}
		writeJSON(w, 200, map[string]any{"resourceInstances": list})
	case strings.HasPrefix(p, "/resource-instance/"):
		f.instanceCall(w, r, strings.Split(strings.TrimPrefix(p, "/resource-instance/"), "/"))
	default:
		writeJSON(w, 404, map[string]string{"message": "no route " + p})
	}
}

func (f *fakeAPI) serviceOfferings(w http.ResponseWriter) {
	var services []map[string]any
	for _, pl := range fakePlans {
		services = append(services, map[string]any{
			"serviceId": "s-" + strings.ToLower(pl.service), "serviceName": pl.service, "serviceURLKey": strings.ToLower(pl.service),
			"serviceProviderId": "sp-test", "serviceProviderName": "Test", "serviceOrgId": "org-test", "serviceDescription": "",
			"serviceLogoURL": "", "serviceOrgName": "Test", "createdAt": "2026-01-01T00:00:00Z", "isDeprecated": false,
			"offerings": []map[string]any{{
				"productTierName": pl.plan, "productTierID": "pt-" + tierKey(pl.plan), "productTierURLKey": tierKey(pl.plan),
				"serviceAPIVersion": "v1", "serviceEnvironmentURLKey": "dev", "serviceModelURLKey": "hosted",
				"serviceEnvironmentID": "se-test", "nebiusRegions": []string{"eu-north1", "us-central1"},
				"AutoApproveSubscription": true, "productTierDocumentation": "", "productTierPricing": map[string]any{},
				"productTierSupport": "", "productTierType": "CUSTOM_TENANCY", "productTierVersion": "1.0",
				"serviceAPIID": "sa-test", "serviceEnvironmentName": "Dev", "serviceEnvironmentType": "DEV",
				"serviceEnvironmentVisibility": "PRIVATE", "serviceLogoURL": "", "serviceModelID": "sm-test",
				"serviceModelName": "hosted", "serviceModelStatus": "READY", "serviceModelType": "CUSTOMER_HOSTED",
				"resourceParameters": []map[string]any{{"urlKey": pl.resourceKey, "resourceId": pl.resourceID, "name": pl.service,
					"isDeprecated": false, "isBackupEnabled": true, "resourceType": "OperatorCRD", "isAutoscalingEnabled": false}},
			}},
		})
	}
	ids := make([]string, 0, len(fakePlans))
	for _, pl := range fakePlans {
		ids = append(ids, "s-"+strings.ToLower(pl.service))
	}
	writeJSON(w, 200, map[string]any{"serviceIds": ids, "services": services})
}

func (f *fakeAPI) listSubscriptions(w http.ResponseWriter) {
	subs := []map[string]any{}
	ids := []string{}
	for _, pl := range fakePlans {
		if id, ok := f.subs[pl.plan]; ok {
			subs = append(subs, map[string]any{"id": id, "productTierId": "pt-" + tierKey(pl.plan),
				"serviceId": "s-" + strings.ToLower(pl.service), "status": "ACTIVE", "defaultSubscription": true,
				"rootUserId": "u", "rootUserOrgId": "o", "rootUserName": "n", "rootUserOrgName": "o", "serviceOrgId": "o",
				"serviceOrgName": "o", "roleType": "root", "createdAt": "2026-01-01T00:00:00Z", "subscriptionOwnerName": "n",
				"serviceName": pl.service, "serviceLogoURL": "", "cloudProviderNames": []string{"nebius"},
				"productTierName": pl.plan, "accountConfigIdentityId": "", "paymentMethodConfigured": false,
				"allowCreatesWhenPaymentNotConfigured": true})
			ids = append(ids, id)
		}
	}
	writeJSON(w, 200, map[string]any{"ids": ids, "subscriptions": subs})
}

// instanceCall serves /resource-instance/{sp}/{svc}/{v}/{env}/{model}/{tier}/{res}[/{id}].
func (f *fakeAPI) instanceCall(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) < 7 {
		writeJSON(w, 404, map[string]string{"message": "bad path"})
		return
	}
	pl := f.planByTier(parts[5])
	if pl == nil {
		writeJSON(w, 404, map[string]string{"message": "unknown plan"})
		return
	}
	if len(parts) == 7 && r.Method == http.MethodPost {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		params, _ := body["requestParams"].(map[string]any)
		f.creates = append(f.creates, params)
		f.seq++
		id := fmt.Sprintf("instance-fake%d", f.seq)
		f.instances[id] = &fakeInstance{id: id, plan: pl.plan, region: fmt.Sprint(body["region"]),
			sub: r.URL.Query().Get("subscriptionId"), status: "DEPLOYING", params: params,
			modified: time.Now(), pendingPolls: 1}
		writeJSON(w, 200, map[string]string{"id": id})
		return
	}
	if len(parts) != 8 {
		writeJSON(w, 404, map[string]string{"message": "bad path"})
		return
	}
	in, ok := f.instances[parts[7]]
	if !ok || in.deleted {
		writeJSON(w, 404, map[string]string{"message": "instance not found"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if in.status == "DELETING" {
			in.deleted = true
		} else if in.pendingPolls > 0 {
			in.pendingPolls--
		} else {
			in.status = "RUNNING"
		}
		writeJSON(w, 200, f.describe(in, pl))
	case http.MethodPut, http.MethodPatch:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		params, _ := body["requestParams"].(map[string]any)
		f.updates = append(f.updates, params)
		for k, v := range params {
			in.params[k] = v
		}
		in.status = "MODIFYING"
		in.pendingPolls = 1
		in.modified = in.modified.Add(time.Second)
		w.WriteHeader(200)
	case http.MethodDelete:
		in.status = "DELETING"
		w.WriteHeader(200)
	}
}

func (f *fakeAPI) describe(in *fakeInstance, pl *fakePlan) map[string]any {
	host := fmt.Sprintf("%s.%s.example.test", strings.ToLower(pl.resourceID), in.id)
	result := map[string]any{}
	for k, v := range in.params {
		if notReturned[k] {
			continue
		}
		result[k] = fmt.Sprint(v)
	}
	if pl.outputs != nil {
		for k, v := range pl.outputs(in.id, host, in.params) {
			result[k] = v
		}
	}
	endpoints := map[string]any{}
	for name, ports := range pl.endpoints {
		prefix := map[string]string{"reader": "reader-", "pooledWriter": "pooler-", "pooledReader": "pooler-reader-"}[name]
		endpoints[name] = map[string]any{"endpoint": prefix + host, "openPorts": ports, "networkingType": "PRIVATE"}
	}
	return map[string]any{
		"id": in.id, "status": in.status, "region": in.region, "cloud_provider": "nebius", "subscriptionId": in.sub,
		"resourceID": pl.resourceID, "last_modified_at": in.modified.UTC().Format(time.RFC3339Nano), "result_params": result,
		"detailedNetworkTopology": map[string]any{
			pl.resourceID: map[string]any{
				"additionalEndpoints": endpoints, "allowedIPRanges": []string{}, "clusterEndpoint": "", "hasCompute": true,
				"main": true, "networkingType": "PUBLIC", "publiclyAccessible": true, "resourceKey": pl.resourceKey,
				"resourceName": pl.service,
				"nodes":        []map[string]any{{"id": in.id + "-0"}},
			},
			"r-obsrv": map[string]any{"allowedIPRanges": []string{"0.0.0.0/0"}, "clusterEndpoint": "obs.example.test",
				"hasCompute": false, "main": false, "networkingType": "PUBLIC", "publiclyAccessible": true,
				"resourceKey": "omnistrateobserv", "resourceName": "Omnistrate Observability"},
		},
		"supportedOperations": []map[string]any{{"name": "Create", "verb": "CREATE", "source": "SYSTEM_WORKFLOW"}},
	}
}

// lastUpdate returns the parameters of the last update request.
func (f *fakeAPI) lastUpdate() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.updates) == 0 {
		return nil
	}
	return f.updates[len(f.updates)-1]
}

// lastCreate returns the parameters of the last create request.
func (f *fakeAPI) lastCreate() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.creates) == 0 {
		return nil
	}
	return f.creates[len(f.creates)-1]
}

// live reports whether an instance exists and is not deleted.
func (f *fakeAPI) live(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	in, ok := f.instances[id]
	return ok && !in.deleted
}
