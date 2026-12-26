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

package checkconfig

import (
	"context"
	"testing"

	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge/info"
)

func TestCheckConfig2ViaCheckConfig(t *testing.T) {
	t.Parallel()

	mkStruct := func(m map[string]any) *structpb.Struct {
		s, err := structpb.NewStruct(m)
		require.NoError(t, err)
		return s
	}

	req := &pulumirpc.CheckConfigRequest{
		Urn:        "urn:pulumi:dev::proj::pulumi:providers:pkg::default",
		Name:       "default",
		Type:       "pulumi:providers:pkg",
		OldInputs:  mkStruct(map[string]any{"region": "us-east-1"}),
		NewInputs:  mkStruct(map[string]any{"region": "us-west-2"}),
		RandomSeed: []byte("seed"),
		OldOutputs: mkStruct(map[string]any{"version": "1.0.0"}),
	}

	t.Run("forwards the request and converts the response", func(t *testing.T) {
		t.Parallel()

		var got *pulumirpc.CheckRequest
		resp, err := CheckConfig2ViaCheckConfig(t.Context(), req,
			func(_ context.Context, r *pulumirpc.CheckRequest) (*pulumirpc.CheckResponse, error) {
				got = r
				return &pulumirpc.CheckResponse{
					Inputs:   r.GetNews(),
					Failures: []*pulumirpc.CheckFailure{{Property: "region", Reason: "bad region"}},
				}, nil
			})
		require.NoError(t, err)

		assert.True(t, proto.Equal(&pulumirpc.CheckRequest{
			Urn:        req.Urn,
			Olds:       req.OldInputs,
			News:       req.NewInputs,
			RandomSeed: req.RandomSeed,
			Name:       req.Name,
			Type:       req.Type,
			OldOutputs: req.OldOutputs,
		}, got), "unexpected CheckRequest: %v", got)

		assert.True(t, proto.Equal(&pulumirpc.CheckConfigResponse{
			Inputs:   req.NewInputs,
			Failures: []*pulumirpc.CheckConfigFailure{{Property: "region", Reason: "bad region"}},
		}, resp), "unexpected CheckConfigResponse: %v", resp)
	})

	t.Run("passes errors through", func(t *testing.T) {
		t.Parallel()

		resp, err := CheckConfig2ViaCheckConfig(t.Context(), req,
			func(context.Context, *pulumirpc.CheckRequest) (*pulumirpc.CheckResponse, error) {
				return nil, status.Error(codes.Unimplemented, "CheckConfig is not implemented")
			})
		assert.Nil(t, resp)
		assert.Equal(t, codes.Unimplemented, status.Code(err))
	})
}

func TestCheckConfigViaCheckConfig2(t *testing.T) {
	t.Parallel()

	mkStruct := func(m map[string]any) *structpb.Struct {
		s, err := structpb.NewStruct(m)
		require.NoError(t, err)
		return s
	}

	req := &pulumirpc.CheckRequest{
		Urn:        "urn:pulumi:dev::proj::pulumi:providers:pkg::default",
		Olds:       mkStruct(map[string]any{"region": "us-east-1"}),
		News:       mkStruct(map[string]any{"region": "us-west-2"}),
		RandomSeed: []byte("seed"),
		Name:       "default",
		Type:       "pulumi:providers:pkg",
		OldOutputs: mkStruct(map[string]any{"version": "1.0.0"}),
	}

	t.Run("forwards the request and drops remediations", func(t *testing.T) {
		t.Parallel()

		var got *pulumirpc.CheckConfigRequest
		resp, err := CheckConfigViaCheckConfig2(t.Context(), req,
			func(_ context.Context, r *pulumirpc.CheckConfigRequest) (*pulumirpc.CheckConfigResponse, error) {
				got = r
				return &pulumirpc.CheckConfigResponse{
					Inputs: r.GetNewInputs(),
					Failures: []*pulumirpc.CheckConfigFailure{{
						Property: "region",
						Reason:   "bad region",
						Remediations: []*pulumirpc.CommandRemediation{{
							Description: "Sign in",
							Command:     []string{"cloud", "login"},
						}},
					}},
				}, nil
			})
		require.NoError(t, err)

		assert.True(t, proto.Equal(&pulumirpc.CheckConfigRequest{
			Urn:        req.Urn,
			Name:       req.Name,
			Type:       req.Type,
			OldInputs:  req.Olds,
			NewInputs:  req.News,
			RandomSeed: req.RandomSeed,
			OldOutputs: req.OldOutputs,
		}, got), "unexpected CheckConfigRequest: %v", got)

		assert.True(t, proto.Equal(&pulumirpc.CheckResponse{
			Inputs:   req.News,
			Failures: []*pulumirpc.CheckFailure{{Property: "region", Reason: "bad region"}},
		}, resp), "unexpected CheckResponse: %v", resp)
	})

	t.Run("passes errors through", func(t *testing.T) {
		t.Parallel()

		resp, err := CheckConfigViaCheckConfig2(t.Context(), req,
			func(context.Context, *pulumirpc.CheckConfigRequest) (*pulumirpc.CheckConfigResponse, error) {
				return nil, status.Error(codes.Internal, "boom")
			})
		assert.Nil(t, resp)
		assert.Equal(t, codes.Internal, status.Code(err))
	})
}

func TestHint(t *testing.T) {
	t.Parallel()

	// A nil hint must stay nil, so that the field is unset in the response.
	assert.Nil(t, Hint(nil))

	for kind, expected := range map[info.HintKind]pulumirpc.Hint_Kind{
		info.HintUnspecified:        pulumirpc.Hint_UNSPECIFIED,
		info.HintDynamicCredentials: pulumirpc.Hint_DYNAMIC_CREDENTIALS,
		info.HintKind(99):           pulumirpc.Hint_UNSPECIFIED,
	} {
		actual := Hint(&info.Hint{Kind: kind, Message: "Use Pulumi ESC"})
		assert.True(t, proto.Equal(&pulumirpc.Hint{Kind: expected, Message: "Use Pulumi ESC"}, actual),
			"unexpected hint for kind %d: %v", kind, actual)
	}
}
