// Copyright 2016-2025, Pulumi Corporation.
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

package tfbridgetests

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"

	crosstestsimpl "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/internal/tests/cross-tests/impl"
	pb "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/internal/providerbuilder"
	tfpf "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/tfbridge"
	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge/info"
)

// A renamed field nested in a SingleNestedAttribute must be translated to its Pulumi name when
// inferring Pulumi inputs from a cty value.
func TestInferPulumiValueSingleNestedAttributeFieldOverride(t *testing.T) {
	t.Parallel()

	prov := pb.NewProvider(pb.NewProviderArgs{
		TypeName: "test",
		ProviderSchema: schema.Schema{
			Attributes: map[string]schema.Attribute{
				"a": schema.SingleNestedAttribute{
					Optional: true,
					Attributes: map[string]schema.Attribute{
						"as": schema.Int64Attribute{Optional: true},
					},
				},
			},
		},
		ConfigureFunc: func(context.Context, provider.ConfigureRequest, *provider.ConfigureResponse) {},
	})

	infos := map[string]*info.Schema{
		"a": {
			Name: "puAttr",
			Elem: &info.Schema{Fields: map[string]*info.Schema{
				"as": {Name: "puNestedAttrField"},
			}},
		},
	}

	got := crosstestsimpl.InferPulumiValue(t,
		tfpf.ShimProvider(prov).Schema(),
		infos,
		cty.ObjectVal(map[string]cty.Value{
			"a": cty.ObjectVal(map[string]cty.Value{
				"as": cty.NumberIntVal(123),
			}),
		}),
	)

	require.Equal(t, resource.PropertyMap{
		"puAttr": resource.NewObjectProperty(resource.PropertyMap{
			"puNestedAttrField": resource.NewNumberProperty(123),
		}),
	}, got)
}
