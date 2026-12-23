// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/openchami/metadata-service/pkg/handlers"
	"github.com/openchami/metadata-service/pkg/smdclient"
)

// TestNestedGroupMetadata creates a group with nested metaData through the API,
// then reads it back from the API and from a member node's /meta-data.
func TestNestedGroupMetadata(t *testing.T) {
	const metaData = `{"scheduler":"slurm","slurm":{"partition":"batch","max_mem":1000000,"weight":0.5,"ports":[6817,6818],"exclusive":true}}`
	const template = `#cloud-config\nwrite_files:\n  - path: /etc/partition\n    content: '{{ ds.meta_data.instance_data.v1.vendor_data.groups[\"compute\"].slurm.partition }}'\n`
	r := newFeatureRouterForTest(t)

	w := serveForTest(r, http.MethodPost, "/groups", `{"metadata":{"name":"compute"},"spec":{"template":"`+template+`","metaData":`+metaData+`}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST returned HTTP %d: %s", w.Code, w.Body)
	}
	type group struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
		Spec struct {
			MetaData map[string]any `json:"metaData"`
		} `json:"spec"`
	}
	var created, stored group
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	w = serveForTest(r, http.MethodGet, "/groups/"+created.Metadata.UID, "")
	if err := json.Unmarshal(w.Body.Bytes(), &stored); err != nil {
		t.Fatalf("GET returned HTTP %d: %v", w.Code, err)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(metaData), &sent); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Spec.MetaData, sent) {
		t.Errorf("stored metaData = %v, want %v", stored.Spec.MetaData, sent)
	}

	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{ID: "x1000c0s0b0n0", NID: 1, IP: "192.0.2.10"})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})
	req := httptest.NewRequest(http.MethodGet, "/meta-data", nil)
	req.RemoteAddr = "192.0.2.10:4321"
	w = httptest.NewRecorder()
	handlers.MetaDataHandler(smd, &StorageAdapter{})(w, req)

	var metadata handlers.MetaData
	if err := yaml.Unmarshal(w.Body.Bytes(), &metadata); err != nil {
		t.Fatalf("/meta-data returned HTTP %d: %v", w.Code, err)
	}
	want := map[string]any{
		"description": "",
		"scheduler":   "slurm",
		"slurm": map[string]any{
			"partition": "batch",
			"max_mem":   1000000, // not 1e+06, which cloud-init reads as a string
			"weight":    0.5,
			"ports":     []any{6817, 6818},
			"exclusive": true,
		},
	}
	if got := metadata.InstanceData.V1.VendorData.Groups["compute"]; !reflect.DeepEqual(got, want) {
		t.Errorf("/meta-data group = %#v\nwant %#v\nbody:\n%s", got, want, w.Body)
	}
}
