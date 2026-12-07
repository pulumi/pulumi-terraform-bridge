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
	"net"
	"sync"
	"sync/atomic"
	"testing"

	v2Schema "github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/plugin"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/provider"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim/schema"
	shimv2 "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim/sdk-v2"
)

type stubCLIVersionEngine struct {
	pulumirpc.EngineClient
	calls atomic.Int32
	fn    func(ctx context.Context, req *pulumirpc.RequirePulumiVersionRequest) error
}

func (s *stubCLIVersionEngine) RequirePulumiVersion(
	ctx context.Context,
	in *pulumirpc.RequirePulumiVersionRequest,
	_ ...grpc.CallOption,
) (*pulumirpc.RequirePulumiVersionResponse, error) {
	s.calls.Add(1)
	if err := s.fn(ctx, in); err != nil {
		return nil, err
	}
	return &pulumirpc.RequirePulumiVersionResponse{}, nil
}

func TestCLIVersionChecker(t *testing.T) {
	t.Parallel()

	t.Run("nil checker defaults to true", func(t *testing.T) {
		t.Parallel()
		var c *cliVersionChecker
		assert.True(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.Nil(t, newCLIVersionChecker(nil))
		assert.Nil(t, newCLIVersionChecker(&provider.HostClient{}))
	})

	t.Run("satisfied version is cached", func(t *testing.T) {
		t.Parallel()
		stub := &stubCLIVersionEngine{
			fn: func(_ context.Context, req *pulumirpc.RequirePulumiVersionRequest) error {
				assert.Equal(t, outputOnlyDetailedDiffMinCLI, req.GetPulumiVersionRange())
				return nil
			},
		}
		c := newCLIVersionCheckerWithClient(stub)
		assert.True(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.True(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.Equal(t, int32(1), stub.calls.Load())
	})

	t.Run("unsatisfied version returns false and caches", func(t *testing.T) {
		t.Parallel()
		stub := &stubCLIVersionEngine{
			fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				return status.Error(
					codes.Unknown,
					`Pulumi CLI version 3.274.1 does not satisfy the version range ">=3.280.0-alpha.0"`,
				)
			},
		}
		c := newCLIVersionCheckerWithClient(stub)
		assert.False(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.False(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.Equal(t, int32(1), stub.calls.Load())
	})

	t.Run("unimplemented RPC returns false and caches", func(t *testing.T) {
		t.Parallel()
		stub := &stubCLIVersionEngine{
			fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				return status.Error(codes.Unimplemented, "method RequirePulumiVersion not implemented")
			},
		}
		c := newCLIVersionCheckerWithClient(stub)
		assert.False(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.False(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.Equal(t, int32(1), stub.calls.Load())
	})

	t.Run("transient RPC errors do not poison cache", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			err  error
		}{
			{
				name: "unavailable",
				err:  status.Error(codes.Unavailable, "connection reset"),
			},
			{
				name: "deadline exceeded",
				err:  status.Error(codes.DeadlineExceeded, "timed out"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var attempt atomic.Int32
				stub := &stubCLIVersionEngine{
					fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
						if attempt.Add(1) == 1 {
							return tc.err
						}
						return nil
					},
				}
				c := newCLIVersionCheckerWithClient(stub)
				assert.False(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
				assert.True(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
				assert.True(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
				assert.Equal(t, int32(2), stub.calls.Load())
			})
		}
	})

	t.Run("canceled context does not poison cache", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		stub := &stubCLIVersionEngine{
			fn: func(ctx context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				return ctx.Err()
			},
		}
		c := newCLIVersionCheckerWithClient(stub)
		assert.False(t, c.satisfies(ctx, outputOnlyDetailedDiffMinCLI))
		assert.True(t, c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI))
		assert.Equal(t, int32(2), stub.calls.Load())
	})

	t.Run("concurrent probes coalesce to one RPC", func(t *testing.T) {
		t.Parallel()
		const workers = 8
		var inFlightOnce sync.Once
		inFlight := make(chan struct{})
		release := make(chan struct{})
		stub := &stubCLIVersionEngine{
			fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				inFlightOnce.Do(func() { close(inFlight) })
				<-release
				return nil
			},
		}
		c := newCLIVersionCheckerWithClient(stub)

		results := make([]bool, workers)
		var startWG sync.WaitGroup
		var doneWG sync.WaitGroup
		startWG.Add(workers)
		doneWG.Add(workers)
		for i := range workers {
			go func(idx int) {
				defer doneWG.Done()
				startWG.Done()
				results[idx] = c.satisfies(t.Context(), outputOnlyDetailedDiffMinCLI)
			}(i)
		}
		startWG.Wait()
		<-inFlight
		close(release)
		doneWG.Wait()

		assert.Equal(t, int32(1), stub.calls.Load())
		for _, res := range results {
			assert.True(t, res)
		}
	})
}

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
}

func TestDiffOutputOnlyDetailedDiffOldVsNewCLI(t *testing.T) {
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

	newsMap, err := plugin.MarshalProperties(resource.NewPropertyMapFromMap(map[string]any{}), plugin.MarshalOptions{})
	require.NoError(t, err)

	newTestProvider := func(engine pulumirpc.EngineClient) *Provider {
		p := &Provider{
			tf:             tfProvider,
			versionChecker: newCLIVersionCheckerWithClient(engine),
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
		return p
	}

	diffReq := &pulumirpc.DiffRequest{
		Id:   "myResource",
		Urn:  "urn:pulumi:test::test::pkg:index:PResource::n1",
		Olds: oldsMap,
		News: newsMap,
	}

	t.Run("old CLI strips non-replace output-only tagsAll entries while keeping Diffs and Changes", func(t *testing.T) {
		t.Parallel()
		p := newTestProvider(&stubCLIVersionEngine{
			fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				return status.Error(
					codes.Unknown,
					`Pulumi CLI version 3.274.1 does not satisfy the version range ">=3.280.0-alpha.0"`,
				)
			},
		})
		resp, err := p.Diff(t.Context(), diffReq)
		require.NoError(t, err)

		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, resp.Changes)
		assert.True(t, resp.HasDetailedDiff)
		assert.Equal(t, []string{"tags", "tagsAll"}, resp.Diffs)
		assert.NotContains(t, resp.DetailedDiff, "tagsAll")
		assert.NotContains(t, resp.DetailedDiff, "tagsAll.added")
		assert.NotContains(t, resp.DetailedDiff, "tagsAll.owner")
		assert.Contains(t, resp.DetailedDiff, "tags.owner")
	})

	t.Run("old CLI keeps HasDetailedDiff true when only tagsAll changes", func(t *testing.T) {
		t.Parallel()
		onlyTagsAllOlds, err := plugin.MarshalProperties(resource.NewPropertyMapFromMap(map[string]any{
			"tagsAll": map[string]any{
				"env": "dev",
			},
		}), plugin.MarshalOptions{})
		require.NoError(t, err)
		onlyTagsAllReq := &pulumirpc.DiffRequest{
			Id:   "myResource",
			Urn:  "urn:pulumi:test::test::pkg:index:PResource::n1",
			Olds: onlyTagsAllOlds,
			News: newsMap,
		}

		oldProv := newTestProvider(&stubCLIVersionEngine{
			fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				return status.Error(
					codes.Unknown,
					`Pulumi CLI version 3.274.1 does not satisfy the version range ">=3.280.0-alpha.0"`,
				)
			},
		})
		oldResp, err := oldProv.Diff(t.Context(), onlyTagsAllReq)
		require.NoError(t, err)
		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, oldResp.Changes)
		assert.True(t, oldResp.HasDetailedDiff)
		assert.Equal(t, []string{"tagsAll"}, oldResp.Diffs)
		assert.Empty(t, oldResp.DetailedDiff)

		newProv := newTestProvider(&stubCLIVersionEngine{
			fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				return nil
			},
		})
		newResp, err := newProv.Diff(t.Context(), onlyTagsAllReq)
		require.NoError(t, err)
		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, newResp.Changes)
		assert.True(t, newResp.HasDetailedDiff)
		assert.Contains(t, newResp.DetailedDiff, "tagsAll.added")
	})

	t.Run("Attach rebuilds versionChecker for old and reattached new CLI", func(t *testing.T) {
		t.Parallel()
		startEngine := func(requireErr error) string {
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			srv := grpc.NewServer()
			pulumirpc.RegisterEngineServer(srv, &grpcTestEngineServer{requireErr: requireErr})
			go func() { _ = srv.Serve(lis) }()
			t.Cleanup(func() {
				srv.Stop()
				_ = lis.Close()
			})
			return lis.Addr().String()
		}

		oldAddr := startEngine(status.Error(
			codes.Unknown,
			`Pulumi CLI version 3.274.1 does not satisfy the version range ">=3.280.0-alpha.0"`,
		))
		newAddr := startEngine(nil)

		p := newTestProvider(nil)
		t.Cleanup(func() {
			if p.host != nil {
				_ = p.host.Close()
			}
		})

		_, err := p.Attach(t.Context(), &pulumirpc.PluginAttach{Address: oldAddr})
		require.NoError(t, err)
		oldResp, err := p.Diff(t.Context(), diffReq)
		require.NoError(t, err)
		assert.NotContains(t, oldResp.DetailedDiff, "tagsAll.added")
		assert.Contains(t, oldResp.DetailedDiff, "tags.owner")

		require.NoError(t, p.host.Close())
		_, err = p.Attach(t.Context(), &pulumirpc.PluginAttach{Address: newAddr})
		require.NoError(t, err)
		newResp, err := p.Diff(t.Context(), diffReq)
		require.NoError(t, err)
		assert.Contains(t, newResp.DetailedDiff, "tagsAll.added")
	})

	t.Run("new CLI keeps full DetailedDiff untouched", func(t *testing.T) {
		t.Parallel()
		p := newTestProvider(&stubCLIVersionEngine{
			fn: func(_ context.Context, _ *pulumirpc.RequirePulumiVersionRequest) error {
				return nil
			},
		})
		resp, err := p.Diff(t.Context(), diffReq)
		require.NoError(t, err)

		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, resp.Changes)
		assert.Equal(t, []string{"tags", "tagsAll"}, resp.Diffs)
		assert.Contains(t, resp.DetailedDiff, "tagsAll.added")
		assert.Contains(t, resp.DetailedDiff, "tagsAll.owner")
		assert.Contains(t, resp.DetailedDiff, "tags.owner")
	})
}

type grpcTestEngineServer struct {
	pulumirpc.UnimplementedEngineServer
	requireErr error
}

func (s *grpcTestEngineServer) RequirePulumiVersion(
	_ context.Context,
	_ *pulumirpc.RequirePulumiVersionRequest,
) (*pulumirpc.RequirePulumiVersionResponse, error) {
	if s.requireErr != nil {
		return nil, s.requireErr
	}
	return &pulumirpc.RequirePulumiVersionResponse{}, nil
}
