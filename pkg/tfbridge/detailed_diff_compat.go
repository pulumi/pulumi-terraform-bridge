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
	"sync"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/provider"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
)

// outputOnlyDetailedDiffMinCLI is the minimum Pulumi CLI version range that
// fixes TranslateDetailedDiff for output-only properties absent from inputs
// (pulumi/pulumi#26012).
const outputOnlyDetailedDiffMinCLI = ">=3.280.0-alpha.0"

// A nil checker treats every version range as satisfied (used when no live
// engine is attached, e.g. in tests).
type cliVersionChecker struct {
	mu      sync.Mutex
	probeMu sync.Mutex
	engine  pulumirpc.EngineClient
	cache   map[string]bool
}

func newCLIVersionChecker(host *provider.HostClient) *cliVersionChecker {
	if host == nil || host.EngineConn() == nil {
		return nil
	}
	return newCLIVersionCheckerWithClient(pulumirpc.NewEngineClient(host.EngineConn()))
}

func newCLIVersionCheckerWithClient(engine pulumirpc.EngineClient) *cliVersionChecker {
	if engine == nil {
		return nil
	}
	return &cliVersionChecker{
		engine: engine,
		cache:  make(map[string]bool),
	}
}

func (c *cliVersionChecker) satisfies(ctx context.Context, versionRange string) bool {
	if c == nil || c.engine == nil {
		return true
	}

	c.mu.Lock()
	if ok, hit := c.cache[versionRange]; hit {
		c.mu.Unlock()
		return ok
	}
	c.mu.Unlock()

	c.probeMu.Lock()
	defer c.probeMu.Unlock()

	c.mu.Lock()
	if ok, hit := c.cache[versionRange]; hit {
		c.mu.Unlock()
		return ok
	}
	c.mu.Unlock()

	_, err := c.engine.RequirePulumiVersion(ctx, &pulumirpc.RequirePulumiVersionRequest{
		PulumiVersionRange: versionRange,
	})
	ok := err == nil

	if err == nil || isCacheableVersionError(ctx, err) {
		c.mu.Lock()
		c.cache[versionRange] = ok
		c.mu.Unlock()
	}
	return ok
}

func isCacheableVersionError(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	code := status.Code(err)
	return code == codes.Unimplemented || code == codes.Unknown
}

func isOutputOnlyProperty(key resource.PropertyKey, tfs shim.SchemaMap, ps map[string]*SchemaInfo) bool {
	_, tfSch, fieldInfo := getInfoFromPulumiName(key, tfs, ps)
	if fieldInfo != nil && fieldInfo.MarkAsComputedOnly != nil && *fieldInfo.MarkAsComputedOnly {
		return true
	}
	return tfSch != nil && tfSch.Computed() && !tfSch.Optional() && !tfSch.Required()
}

// Pulumi CLI versions prior to outputOnlyDetailedDiffMinCLI compare Old.Outputs
// against New.Inputs in TranslateDetailedDiff, misrendering output-only
// DetailedDiff entries as deletions. Callers must compute Changes, Diffs, and
// Replaces before calling this filter.
func filterOutputOnlyDetailedDiff(
	detailedDiff map[string]*pulumirpc.PropertyDiff,
	olds, news resource.PropertyMap,
	tfs shim.SchemaMap,
	ps map[string]*SchemaInfo,
) {
	if len(detailedDiff) == 0 {
		return
	}

	outputOnlyCache := make(map[resource.PropertyKey]bool)
	for path, diff := range detailedDiff {
		if isReplaceDiff(diff) {
			continue
		}
		key, ok := topLevelPropertyKey(path)
		if !ok {
			continue
		}
		if newVal, inNews := news[key]; inNews && !newVal.IsNull() {
			continue
		}
		if oldVal, inOlds := olds[key]; !inOlds || oldVal.IsNull() {
			continue
		}
		outputOnly, cached := outputOnlyCache[key]
		if !cached {
			outputOnly = isOutputOnlyProperty(key, tfs, ps)
			outputOnlyCache[key] = outputOnly
		}
		if outputOnly {
			delete(detailedDiff, path)
		}
	}
}

func isReplaceDiff(d *pulumirpc.PropertyDiff) bool {
	if d == nil {
		return false
	}
	return d.Kind == pulumirpc.PropertyDiff_ADD_REPLACE ||
		d.Kind == pulumirpc.PropertyDiff_UPDATE_REPLACE ||
		d.Kind == pulumirpc.PropertyDiff_DELETE_REPLACE
}

func topLevelPropertyKey(path string) (resource.PropertyKey, bool) {
	if elems, err := resource.ParsePropertyPath(path); err == nil && len(elems) > 0 {
		if key, ok := elems[0].(string); ok {
			return resource.PropertyKey(key), true
		}
		return "", false
	}
	if path == "" {
		return "", false
	}
	// Match TranslateDetailedDiff, which treats unparseable paths as a single top-level key.
	return resource.PropertyKey(path), true
}
