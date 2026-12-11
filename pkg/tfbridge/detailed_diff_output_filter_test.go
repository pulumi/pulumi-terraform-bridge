// Copyright 2016-2026, Pulumi Corporation.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tfbridge

import (
	"context"
	"testing"

	v2Schema "github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/plugin"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim/schema"
	shimv2 "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim/sdk-v2"
)

func TestIsOutputOnlyProperty(t *testing.T) {
	t.Parallel()

	tfs := schema.SchemaMap{
		"computed_attr": (&schema.Schema{
			Type:     shim.TypeString,
			Computed: true,
		}).Shim(),
		"computed_optional": (&schema.Schema{
			Type:     shim.TypeMap,
			Optional: true,
			Computed: true,
		}).Shim(),
		"optional_attr": (&schema.Schema{
			Type:     shim.TypeString,
			Optional: true,
		}).Shim(),
		"required_attr": (&schema.Schema{
			Type:     shim.TypeString,
			Required: true,
		}).Shim(),
		"renamed_tf": (&schema.Schema{
			Type:     shim.TypeMap,
			Optional: true,
			Computed: true,
		}).Shim(),
	}

	t.Run("computed-only TF schema is output-only even with MarkAsOptional", func(t *testing.T) {
		t.Parallel()
		ps := map[string]*SchemaInfo{
			"computed_attr": {MarkAsOptional: True()},
		}
		assert.True(t, isOutputOnlyProperty("computedAttr", tfs, ps))
	})

	t.Run("computed+optional with MarkAsComputedOnly is output-only even with MarkAsOptional", func(t *testing.T) {
		t.Parallel()
		for _, markAsOptional := range []*bool{nil, False(), True()} {
			ps := map[string]*SchemaInfo{
				"computed_optional": {
					MarkAsComputedOnly: True(),
					MarkAsOptional:     markAsOptional,
				},
			}
			assert.True(t, isOutputOnlyProperty("computedOptional", tfs, ps))
		}
	})

	t.Run("computed+optional without MarkAsComputedOnly is not output-only", func(t *testing.T) {
		t.Parallel()
		assert.False(t, isOutputOnlyProperty("computedOptional", tfs, nil))
	})

	t.Run("optional and required inputs are not output-only", func(t *testing.T) {
		t.Parallel()
		assert.False(t, isOutputOnlyProperty("optionalAttr", tfs, nil))
		assert.False(t, isOutputOnlyProperty("requiredAttr", tfs, nil))
	})

	t.Run("custom SchemaInfo.Name override is resolved", func(t *testing.T) {
		t.Parallel()
		ps := map[string]*SchemaInfo{
			"renamed_tf": {
				Name:               "customTagsAll",
				MarkAsComputedOnly: True(),
			},
		}
		assert.True(t, isOutputOnlyProperty("customTagsAll", tfs, ps))
	})
}

func TestFilterOutputOnlyDetailedDiff(t *testing.T) {
	t.Parallel()

	tfs := schema.SchemaMap{
		"tags_all": (&schema.Schema{
			Type:     shim.TypeMap,
			Optional: true,
			Computed: true,
		}).Shim(),
		"tags": (&schema.Schema{
			Type:     shim.TypeMap,
			Optional: true,
		}).Shim(),
		"computed_replace": (&schema.Schema{
			Type:     shim.TypeString,
			Computed: true,
		}).Shim(),
		"name": (&schema.Schema{
			Type:     shim.TypeString,
			Optional: true,
		}).Shim(),
	}
	ps := map[string]*SchemaInfo{
		"tags_all": {MarkAsComputedOnly: True(), MarkAsOptional: False()},
	}

	olds := resource.PropertyMap{
		"tagsAll": resource.NewObjectProperty(resource.PropertyMap{
			"env": resource.NewStringProperty("dev"),
		}),
		"tags": resource.NewObjectProperty(resource.PropertyMap{
			"owner": resource.NewStringProperty("team-a"),
		}),
		"computedReplace": resource.NewStringProperty("old"),
	}
	news := resource.PropertyMap{
		"name": resource.NewStringProperty("bucket"),
	}

	detailedDiff := map[string]*pulumirpc.PropertyDiff{
		"tagsAll.env":     {Kind: pulumirpc.PropertyDiff_DELETE},
		"tagsAll.added":   {Kind: pulumirpc.PropertyDiff_ADD},
		`tagsAll["a.b"]`:  {Kind: pulumirpc.PropertyDiff_UPDATE},
		"tags.owner":      {Kind: pulumirpc.PropertyDiff_DELETE},
		"name":            {Kind: pulumirpc.PropertyDiff_ADD},
		"computedReplace": {Kind: pulumirpc.PropertyDiff_UPDATE_REPLACE},
	}

	filterOutputOnlyDetailedDiff(detailedDiff, olds, news, tfs, ps)

	assert.Equal(t, map[string]*pulumirpc.PropertyDiff{
		"tags.owner":      {Kind: pulumirpc.PropertyDiff_DELETE},
		"name":            {Kind: pulumirpc.PropertyDiff_ADD},
		"computedReplace": {Kind: pulumirpc.PropertyDiff_UPDATE_REPLACE},
	}, detailedDiff)

	t.Run("presence guards in olds and news", func(t *testing.T) {
		t.Parallel()
		devTags := resource.NewObjectProperty(resource.PropertyMap{
			"env": resource.NewStringProperty("dev"),
		})
		prodTags := resource.NewObjectProperty(resource.PropertyMap{
			"env": resource.NewStringProperty("prod"),
		})
		for _, tc := range []struct {
			name     string
			olds     resource.PropertyMap
			news     resource.PropertyMap
			wantKept bool
		}{
			{
				name:     "non-null in news is kept",
				olds:     resource.PropertyMap{"tagsAll": devTags},
				news:     resource.PropertyMap{"tagsAll": prodTags},
				wantKept: true,
			},
			{
				name:     "explicit null in news is stripped",
				olds:     resource.PropertyMap{"tagsAll": devTags},
				news:     resource.PropertyMap{"tagsAll": resource.NewNullProperty()},
				wantKept: false,
			},
			{
				name:     "missing from olds is kept",
				olds:     resource.PropertyMap{},
				news:     resource.PropertyMap{},
				wantKept: true,
			},
			{
				name:     "explicit null in olds is kept",
				olds:     resource.PropertyMap{"tagsAll": resource.NewNullProperty()},
				news:     resource.PropertyMap{},
				wantKept: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dd := map[string]*pulumirpc.PropertyDiff{
					"tagsAll.added": {Kind: pulumirpc.PropertyDiff_ADD},
				}
				filterOutputOnlyDetailedDiff(dd, tc.olds, tc.news, tfs, ps)
				if tc.wantKept {
					assert.Contains(t, dd, "tagsAll.added")
				} else {
					assert.NotContains(t, dd, "tagsAll.added")
				}
			})
		}
	})
}

func TestDiffFiltersOutputOnlyDetailedDiff(t *testing.T) {
	t.Parallel()

	tfProvider := shimv2.NewProvider(&v2Schema.Provider{
		ResourcesMap: map[string]*v2Schema.Resource{
			"p_resource": {
				Schema: map[string]*v2Schema.Schema{
					"tags": {
						Type:     v2Schema.TypeMap,
						Optional: true,
						Elem:     &v2Schema.Schema{Type: v2Schema.TypeString},
					},
					"tags_all": {
						Type:     v2Schema.TypeMap,
						Optional: true,
						Computed: true,
						Elem:     &v2Schema.Schema{Type: v2Schema.TypeString},
					},
				},
				CustomizeDiff: func(_ context.Context, d *v2Schema.ResourceDiff, _ any) error {
					return d.SetNew("tags_all", map[string]any{
						"env":   "dev",
						"added": "new-val",
					})
				},
			},
		},
	})

	p := &Provider{
		tf: tfProvider,
		info: ProviderInfo{
			Name: "pkg",
			Resources: map[string]*ResourceInfo{
				"p_resource": {
					Tok: "pkg:index:PResource",
					Fields: map[string]*SchemaInfo{
						"tags_all": {
							MarkAsComputedOnly: True(),
							MarkAsOptional:     False(),
						},
					},
				},
			},
		},
	}
	p.initResourceMaps()

	newsMap, err := plugin.MarshalProperties(resource.NewPropertyMapFromMap(map[string]any{}), plugin.MarshalOptions{})
	require.NoError(t, err)

	t.Run("strips non-replace output-only tagsAll entries while keeping Diffs and Changes", func(t *testing.T) {
		t.Parallel()
		oldsMap, err := plugin.MarshalProperties(resource.NewPropertyMapFromMap(map[string]any{
			"tags": map[string]any{
				"owner": "team-a",
			},
			"tagsAll": map[string]any{
				"env":   "dev",
				"owner": "team-a",
			},
		}), plugin.MarshalOptions{})
		require.NoError(t, err)

		resp, err := p.Diff(t.Context(), &pulumirpc.DiffRequest{
			Id:   "myResource",
			Urn:  "urn:pulumi:test::test::pkg:index:PResource::n1",
			Olds: oldsMap,
			News: newsMap,
		})
		require.NoError(t, err)

		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, resp.Changes)
		assert.True(t, resp.HasDetailedDiff)
		assert.Equal(t, []string{"tags", "tagsAll"}, resp.Diffs)
		assert.NotContains(t, resp.DetailedDiff, "tagsAll")
		assert.NotContains(t, resp.DetailedDiff, "tagsAll.added")
		assert.NotContains(t, resp.DetailedDiff, "tagsAll.owner")
		assert.Contains(t, resp.DetailedDiff, "tags.owner")
	})

	t.Run("keeps HasDetailedDiff true when only tagsAll changes", func(t *testing.T) {
		t.Parallel()
		onlyTagsAllOlds, err := plugin.MarshalProperties(resource.NewPropertyMapFromMap(map[string]any{
			"tagsAll": map[string]any{
				"env": "dev",
			},
		}), plugin.MarshalOptions{})
		require.NoError(t, err)

		resp, err := p.Diff(t.Context(), &pulumirpc.DiffRequest{
			Id:   "myResource",
			Urn:  "urn:pulumi:test::test::pkg:index:PResource::n1",
			Olds: onlyTagsAllOlds,
			News: newsMap,
		})
		require.NoError(t, err)

		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, resp.Changes)
		assert.True(t, resp.HasDetailedDiff)
		assert.Equal(t, []string{"tagsAll"}, resp.Diffs)
		assert.Empty(t, resp.DetailedDiff)
	})
}
