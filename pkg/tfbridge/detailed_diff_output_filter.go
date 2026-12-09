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
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"

	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
)

func isOutputOnlyProperty(key resource.PropertyKey, tfs shim.SchemaMap, ps map[string]*SchemaInfo) bool {
	_, tfSch, fieldInfo := getInfoFromPulumiName(key, tfs, ps)
	if fieldInfo != nil && fieldInfo.MarkAsComputedOnly != nil && *fieldInfo.MarkAsComputedOnly {
		return true
	}
	return tfSch != nil && tfSch.Computed() && !tfSch.Optional() && !tfSch.Required()
}

// The engine's TranslateDetailedDiff compares Old.Outputs against New.Inputs,
// so output-only DetailedDiff entries render as deletions. Callers must
// compute Changes, Diffs, and Replaces before calling this filter.
//
// TODO(pulumi/pulumi#26087): Remove once the engine supports output-to-output diffs.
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
