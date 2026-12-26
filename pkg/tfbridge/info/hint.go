// Copyright 2026, Pulumi Corporation.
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

package info

// Hint points the user to a Pulumi feature that helps with a configuration check failure. The provider writes its
// text, and the Pulumi CLI decides whether to show it.
type Hint struct {
	// Kind says which Pulumi feature the hint is about.
	Kind HintKind
	// Message is the text that the Pulumi CLI shows if it decides to show the hint. It may span several lines.
	Message string
}

// HintKind is the Pulumi feature that a [Hint] is about.
type HintKind int

const (
	// HintUnspecified means that no hint is relevant.
	HintUnspecified HintKind = iota
	// HintDynamicCredentials means that the failure comes from missing, rejected or expired credentials, so short-lived
	// credentials from an identity provider, for example through OIDC, may help. Don't use it for configuration
	// mistakes such as an unknown profile.
	HintDynamicCredentials
)
