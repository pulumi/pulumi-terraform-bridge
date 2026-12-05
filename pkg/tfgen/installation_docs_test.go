package tfgen

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hexops/autogold/v2"
	"github.com/pulumi/pulumi/sdk/v3/go/common/diag"
	"github.com/pulumi/pulumi/sdk/v3/go/common/diag/colors"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yuin/goldmark"

	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"
	sdkv2 "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim/sdk-v2"
)

func TestPlainDocsParser(t *testing.T) {
	t.Parallel()

	type testCase struct {
		// The name of the test case.
		name    string
		desc    string
		docFile DocFile
		edits   editRules
	}
	// Mock provider for test conversion
	p := tfbridge.ProviderInfo{
		Name: "simple",
		P: sdkv2.NewProvider(&schema.Provider{
			ResourcesMap: map[string]*schema.Resource{
				"simple_resource": {
					Schema: map[string]*schema.Schema{
						"input_one": {
							Type:     schema.TypeString,
							Optional: true,
						},
						"input_two": {
							Type:     schema.TypeString,
							Optional: true,
						},
					},
				},
			},
		}),
	}
	pclsMap := make(map[string]translatedExample)

	tests := []testCase{
		{
			name: "index",
			desc: "Converts index.md file into Pulumi installation file",
			docFile: DocFile{
				Content: []byte(readfile(t, "test_data/convert-index-file/input.md")),
			},
			edits: defaultEditRules(),
		},
		{
			name: "editRules",
			// Discovered while generating docs for Libvirt - the test case has an incorrect ```hcl
			// on what should be a shell script. The provider's edit rule removes this.
			desc: "Applies provider supplied edit rules",
			docFile: DocFile{
				Content: []byte(readfile(t, "test_data/convert-index-file-edit-rules/input.md")),
			},
			edits: append(
				defaultEditRules(),
				tfbridge.DocsEdit{
					Edit: func(_ string, content []byte) ([]byte, error) {
						return bytes.ReplaceAll(
							content,
							[]byte("shell environment variable.\n\n```hcl"),
							[]byte("shell environment variable.\n\n```"),
						), nil
					},
				},
			),
		},
		{
			// Discovered while generating docs for SD-WAN.
			// Tests whether the custom table renderer is used correctly in docsgen overall.
			name: "table",
			desc: "Transforms table correctly",
			docFile: DocFile{
				Content: []byte(readfile(t, "test_data/convert-index-file-with-table/input.md")),
			},
			edits: defaultEditRules(),
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" {
				t.Skipf("Skipping on Windows due to a newline handling issue")
			}
			g := &Generator{
				sink: mockSink{t},
				info: tfbridge.ProviderInfo{
					Golang: &tfbridge.GolangInfo{
						ImportBasePath: "github.com/pulumi/pulumi-libvirt/sdk/go/libvirt",
					},
					Repository: "https://github.com/pulumi/pulumi-libvirt",
				},
				cliConverterState: &cliConverter{
					info: p,
					pcls: pclsMap,
				},
				editRules: tt.edits,
				language:  RegistryDocs,
				pkg:       tokens.NewPackageToken("libvirt"),
			}
			actual, err := plainDocsParser(&tt.docFile, g)
			require.NoError(t, err)
			autogold.ExpectFile(t, autogold.Raw(string(actual)))
		})
	}
}

func TestPlainDocsParserPreservesHCLExamples(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skipf("Skipping on Windows due to a newline handling issue")
	}

	p := tfbridge.ProviderInfo{
		Name:       "simple",
		Repository: "https://github.com/pulumi/pulumi-simple",
		Golang:     &tfbridge.GolangInfo{ImportBasePath: "github.com/pulumi/pulumi-simple/sdk/go/simple"},
		Resources:  map[string]*tfbridge.ResourceInfo{"simple_resource": {Tok: "simple:index:resource"}},
		P: sdkv2.NewProvider(&schema.Provider{
			ResourcesMap: map[string]*schema.Resource{
				"simple_resource": {
					Schema: map[string]*schema.Schema{
						"input_one": {
							Type:     schema.TypeString,
							Optional: true,
						},
					},
				},
			},
		}),
	}
	g, err := NewGenerator(GeneratorOptions{
		Package:      p.Name,
		Language:     RegistryDocs,
		PluginHost:   newTestPluginHost(),
		ProviderInfo: p,
		Root:         afero.NewMemMapFs(),
		Sink:         diag.DefaultSink(io.Discard, io.Discard, diag.FormatOptions{Color: colors.Never}),
	})
	require.NoError(t, err)
	res, err := g.generateSchemaResult(context.Background())
	require.NoError(t, err)
	g.providerShim.schema, err = json.Marshal(res.PackageSpec)
	require.NoError(t, err)

	docFile := DocFile{Content: []byte("# Simple Provider\n\n" +
		"Use the Terraform provider from hashicorp.\n\n" +
		"## Example Usage\n\n" +
		"```hcl\n" +
		"resource \"simple_resource\" \"a_resource\" {\n" +
		"  input_one = \"managed-by-terraform\"\n" +
		"}\n" +
		"```\n")}

	actual, err := plainDocsParser(&docFile, g)
	require.NoError(t, err)
	hclBlock := regexp.MustCompile(`(?s)\{\{% choosable language hcl %\}\}.*?\{\{% /choosable %\}\}`).
		FindString(string(actual))
	require.NotEmpty(t, hclBlock, "expected an HCL example in:\n%s", actual)
	assert.Contains(t, hclBlock, "terraform {", "edit rules rewrote the HCL example's terraform block")
	assert.Contains(t, hclBlock, `input_one = "managed-by-terraform"`, "edit rules rewrote a string in the HCL example")
	assert.Contains(t, string(actual), "Use the Pulumi provider from pulumi.",
		"edit rules no longer rewrite prose outside HCL examples")
}

func TestDisplayNameFallback(t *testing.T) {
	t.Parallel()

	type testCase struct {
		// The name of the test case.
		name        string
		displayName string
		pkgName     string
		expected    string
	}

	tests := []testCase{
		{
			name:        "Uses Display Name",
			displayName: "Unicorn",
			pkgName:     "Horse",
			expected:    "Unicorn",
		},
		{
			name:     "Defaults to pkgName as provider name",
			pkgName:  "Horse",
			expected: "Horse",
		},
		{
			name:     "Capitalizes pkgName if lower case",
			pkgName:  "shetlandpony",
			expected: "Shetlandpony",
		},
		{
			name:        "Does not alter Display Name",
			displayName: "Palo Alto Networks Cloud NGFW For AWS Provider",
			pkgName:     "cloudngfwaws",
			expected:    "Palo Alto Networks Cloud NGFW For AWS Provider",
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" {
				t.Skipf("Skipping on Windows due to a newline handling issue")
			}
			g := &Generator{
				info: tfbridge.ProviderInfo{
					DisplayName: tt.displayName,
				},
				pkg: tokens.NewPackageToken(tokens.PackageName(tt.pkgName)),
			}
			actual := getProviderDisplayName(g)

			assert.Equal(t, tt.expected, actual)
		})
	}
}

func TestTrimFrontmatter(t *testing.T) {
	t.Parallel()
	type testCase struct {
		// The name of the test case.
		name     string
		input    string
		expected string
	}

	tests := []testCase{
		{
			name:     "Strips Upstream Frontmatter",
			input:    readfile(t, "test_data/strip-front-matter/openstack-input.md"),
			expected: readfile(t, "test_data/strip-front-matter/openstack-expected.md"),
		},
		{
			name:     "Returns Body If No Frontmatter",
			input:    readfile(t, "test_data/strip-front-matter/artifactory-input.md"),
			expected: readfile(t, "test_data/strip-front-matter/artifactory-expected.md"),
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skipf("Skipping on Windows due to a test setup issue")
			}
			t.Parallel()
			actual := trimFrontMatter([]byte(tt.input))
			assertEqualHTML(t, tt.expected, string(actual))
		})
	}
}

func TestRemoveTitle(t *testing.T) {
	t.Parallel()
	type testCase struct {
		// The name of the test case.
		name     string
		input    string
		expected string
	}

	tests := []testCase{
		{
			name:     "Strips Title Placed Anywhere",
			input:    readfile(t, "test_data/remove-title/openstack-input.md"),
			expected: readfile(t, "test_data/remove-title/openstack-expected.md"),
		},
		{
			name:     "Strips Title On Top",
			input:    readfile(t, "test_data/remove-title/artifactory-input.md"),
			expected: readfile(t, "test_data/remove-title/artifactory-expected.md"),
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skipf("Skipping on Windows due to a test setup issue")
			}
			t.Parallel()
			actual, err := removeTitle([]byte(tt.input))
			assert.NoError(t, err)
			assertEqualHTML(t, tt.expected, string(actual))
		})
	}
}

//nolint:lll
func TestWriteInstallationInstructions(t *testing.T) {
	t.Parallel()

	type testCase struct {
		// The name of the test case.
		name        string
		info        tfbridge.ProviderInfo
		displayName string
		packageName string
		expected    autogold.Value
	}

	tests := []testCase{
		{
			name: "Generates Install Information From Package Name",
			expected: autogold.Expect("## Installation\n\n" +
				"The testcase provider is available as a package in all Pulumi languages:\n\n" +
				"* JavaScript/TypeScript: [`@pulumi/testcase`](https://www.npmjs.com/package/@pulumi/testcase)\n" +
				"* Python: [`pulumi-testcase`](https://pypi.org/project/pulumi-testcase/)\n" +
				"* Go: [`github.com/pulumi/pulumi-testcase/sdk/v3/go/pulumi-testcase`](https://github.com/pulumi/pulumi-testcase)\n" +
				"* .NET: [`Pulumi.Testcase`](https://www.nuget.org/packages/Pulumi.Testcase)\n" +
				"* Java: [`com.pulumi/testcase`](https://central.sonatype.com/artifact/com.pulumi/testcase)\n\n"),
			info: tfbridge.ProviderInfo{
				Golang:     &tfbridge.GolangInfo{ImportBasePath: "github.com/pulumi/pulumi-testcase/sdk/v3/go/pulumi-testcase"},
				GitHubOrg:  "pulumi",
				Repository: "pulumi-testcase",
			},
			displayName: "testcase",
			packageName: "testcase",
		},
		{
			name: "Generates Install Information From Display And Package Names",
			expected: autogold.Expect("## Installation\n\n" +
				"The Test Case provider is available as a package in all Pulumi languages:\n\n" +
				"* JavaScript/TypeScript: [`@pulumi/testcase`](https://www.npmjs.com/package/@pulumi/testcase)\n" +
				"* Python: [`pulumi-testcase`](https://pypi.org/project/pulumi-testcase/)\n" +
				"* Go: [`github.com/pulumi/pulumi-testcase/sdk/v3/go/pulumi-testcase`](https://github.com/pulumi/pulumi-testcase)\n" +
				"* .NET: [`Pulumi.Testcase`](https://www.nuget.org/packages/Pulumi.Testcase)\n" +
				"* Java: [`com.pulumi/testcase`](https://central.sonatype.com/artifact/com.pulumi/testcase)\n\n"),
			info: tfbridge.ProviderInfo{
				Golang:     &tfbridge.GolangInfo{ImportBasePath: "github.com/pulumi/pulumi-testcase/sdk/v3/go/pulumi-testcase"},
				GitHubOrg:  "pulumi",
				Repository: "pulumi-testcase",
			},
			displayName: "Test Case",
			packageName: "testcase",
		},
		{
			name: "Generates Generation Instruction For Dynamically Bridged Provider Using GitHub Org And Source Repo",
			expected: autogold.Expect("## Generate Provider\n\n" +
				"The Test Case provider must be installed as a Local Package by following the " +
				"[instructions for Any Terraform Provider](https://www.pulumi.com/registry/packages/terraform-provider/):\n\n" +
				"```bash\npulumi package add terraform-provider unicorncorp/testcase\n```\n"),
			info: tfbridge.ProviderInfo{
				Golang:     &tfbridge.GolangInfo{ImportBasePath: "github.com/pulumi/pulumi-testcase/sdk/v3/go/pulumi-testcase"},
				GitHubOrg:  "unicorncorp",
				Repository: "terraform-provider-testcase",
			},
			displayName: "Test Case",
			packageName: "testcase",
		},
		{
			name:     "Uses The CSharp Namespace For The NuGet Package",
			expected: autogold.Expect("## Installation\n\nThe ElasticCloud (EC) provider is available as a package in all Pulumi languages:\n\n* JavaScript/TypeScript: [`@pulumi/ec`](https://www.npmjs.com/package/@pulumi/ec)\n* Python: [`pulumi-ec`](https://pypi.org/project/pulumi-ec/)\n* Go: [`github.com/pulumi/pulumi-ec/sdk/go/ec`](https://github.com/pulumi/pulumi-ec)\n* .NET: [`Pulumi.ElasticCloud`](https://www.nuget.org/packages/Pulumi.ElasticCloud)\n* Java: [`com.pulumi/ec`](https://central.sonatype.com/artifact/com.pulumi/ec)\n\n"),
			info: tfbridge.ProviderInfo{
				Golang:     &tfbridge.GolangInfo{ImportBasePath: "github.com/pulumi/pulumi-ec/sdk/go/ec"},
				CSharp:     &tfbridge.CSharpInfo{Namespaces: map[string]string{"ec": "ElasticCloud"}},
				GitHubOrg:  "elastic",
				Repository: "https://github.com/pulumi/pulumi-ec",
			},
			displayName: "ElasticCloud (EC)",
			packageName: "ec",
		},
		{
			name:     "Uses Each Language's Package Name When Published Outside The Pulumi Namespace",
			expected: autogold.Expect("## Installation\n\nThe Vercel provider is available as a package in all Pulumi languages:\n\n* JavaScript/TypeScript: [`@pulumiverse/vercel`](https://www.npmjs.com/package/@pulumiverse/vercel)\n* Python: [`pulumiverse-vercel`](https://pypi.org/project/pulumiverse-vercel/)\n* Go: [`github.com/pulumiverse/pulumi-vercel/sdk/v5/go/vercel`](https://github.com/pulumiverse/pulumi-vercel)\n* .NET: [`Pulumiverse.Vercel`](https://www.nuget.org/packages/Pulumiverse.Vercel)\n* Java: [`com.pulumiverse/vercel`](https://central.sonatype.com/artifact/com.pulumiverse/vercel)\n\n"),
			info: tfbridge.ProviderInfo{
				JavaScript: &tfbridge.JavaScriptInfo{PackageName: "@pulumiverse/vercel"},
				Python:     &tfbridge.PythonInfo{PackageName: "pulumiverse_vercel"},
				Golang:     &tfbridge.GolangInfo{ImportBasePath: "github.com/pulumiverse/pulumi-vercel/sdk/v5/go/vercel"},
				CSharp:     &tfbridge.CSharpInfo{RootNamespace: "Pulumiverse"},
				Java:       &tfbridge.JavaInfo{BasePackage: "com.pulumiverse"},
				GitHubOrg:  "vercel",
				Repository: "https://github.com/pulumiverse/pulumi-vercel",
			},
			displayName: "Vercel",
			packageName: "vercel",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skipf("Skipping on Windows due to a test setup issue")
			}
			t.Parallel()
			actual := writeInstallationInstructions(tt.info, tt.displayName, tt.packageName)
			tt.expected.Equal(t, actual)
		})
	}
}

func TestCSharpPackageName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		info     tfbridge.ProviderInfo
		pkgName  string
		expected string
	}{
		{
			name:     "Uses the declared C# namespace capitalization",
			info:     tfbridge.ProviderInfo{CSharp: &tfbridge.CSharpInfo{Namespaces: map[string]string{"azuread": "AzureAD"}}},
			pkgName:  "azuread",
			expected: "Pulumi.AzureAD",
		},
		{
			name:     "Keeps mixed-case segments from the declared namespace",
			info:     tfbridge.ProviderInfo{CSharp: &tfbridge.CSharpInfo{Namespaces: map[string]string{"f5bigip": "F5BigIP"}}},
			pkgName:  "f5bigip",
			expected: "Pulumi.F5BigIP",
		},
		{
			name:     "Title-cases the package name when no namespace is declared",
			info:     tfbridge.ProviderInfo{},
			pkgName:  "testcase",
			expected: "Pulumi.Testcase",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, sdkPackageNames(tt.info, tt.pkgName).nuget)
		})
	}
}

func TestWriteOverviewHeader(t *testing.T) {
	t.Parallel()
	type testCase struct {
		// The name of the test case.
		name     string
		input    string
		expected string
	}

	testCases := []testCase{
		{
			name:     "Writes When Content Exists",
			input:    readTestFile(t, "write-overview-header/with-overview-text.md"),
			expected: "## Overview\n\n",
		},
		{
			name:     "Does Not Write For Empty Overview",
			input:    readTestFile(t, "write-overview-header/empty-overview.md"),
			expected: "",
		},
		{
			name:     "Does Not Write For Empty Content",
			input:    "",
			expected: "",
		},
	}
	for _, tt := range testCases {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			actual := getOverviewHeader([]byte(tt.input))
			assert.Equal(t, tt.expected, actual)
		})
	}

	// The following mirrors the way that the result of `writeOverviewHeader` gets applied to our installation doc.
	contextTest := testCase{
		name:     "Does Not Write For Empty Overview With Context",
		input:    readTestFile(t, "write-overview-header/empty-overview-with-context-input.md"),
		expected: readTestFile(t, "write-overview-header/empty-overview-with-context-expected.md"),
	}
	t.Run(contextTest.name, func(t *testing.T) {
		t.Parallel()
		text, err := removeTitle([]byte(contextTest.input))
		require.NoError(t, err)
		header := getOverviewHeader(text)
		actual := header + string(text)
		assertEqualHTML(t, contextTest.expected, actual)
	})
}

func TestWriteFrontMatter(t *testing.T) {
	t.Parallel()

	type testCase struct {
		// The name of the test case.
		name         string
		providerName string
		expected     string
	}

	tc := testCase{
		name:         "Generates Front Matter for installation-configuration.md",
		providerName: "Test",
		expected: delimiter +
			"# *** WARNING: This file was auto-generated. " +
			"Do not edit by hand unless you're certain you know what you are doing! ***\n" +
			"title: Test Provider\n" +
			"meta_desc: Provides an overview on how to configure the Pulumi Test provider.\n" +
			"layout: package\n" +
			delimiter +
			"\n",
	}

	t.Run(tc.name, func(t *testing.T) {
		t.Parallel()
		actual := writeFrontMatter(tc.providerName)
		require.Equal(t, tc.expected, actual)
	})
}

func TestTranslateCodeBlocks(t *testing.T) {
	t.Parallel()
	type testCase struct {
		name       string
		desc       string
		contentStr string
		g          *Generator
	}
	providerInfo := tfbridge.ProviderInfo{
		Name: "simple",
		P: sdkv2.NewProvider(&schema.Provider{
			Schema: map[string]*schema.Schema{
				"user_name":   {Type: schema.TypeString, Optional: true},
				"tenant_name": {Type: schema.TypeString, Optional: true},
				"password":    {Type: schema.TypeString, Optional: true, Sensitive: true},
				"auth_url":    {Type: schema.TypeString, Optional: true},
				"region":      {Type: schema.TypeString, Optional: true},
			},
			ResourcesMap: map[string]*schema.Resource{
				"simple_resource": {
					Schema: map[string]*schema.Schema{
						"input_one": {
							Type:     schema.TypeString,
							Optional: true,
						},
						"input_two": {
							Type:     schema.TypeString,
							Optional: true,
						},
					},
				},
			},
			DataSourcesMap: map[string]*schema.Resource{
				"simple_data_source": {
					Schema: map[string]*schema.Schema{},
				},
			},
		}),
		Resources: map[string]*tfbridge.ResourceInfo{
			"simple_resource": {
				Tok: "simple:index:resource",
				Fields: map[string]*tfbridge.SchemaInfo{
					"input_one": {
						Name: "renamedInput1",
					},
				},
			},
		},
		DataSources: map[string]*tfbridge.DataSourceInfo{
			"simple_data_source": {
				Tok: "simple:index:dataSource",
			},
		},
	}
	generator, err := NewGenerator(GeneratorOptions{
		Package:      "simple",
		Language:     RegistryDocs,
		PluginHost:   newTestPluginHost(),
		ProviderInfo: providerInfo,
	})
	assert.NoError(t, err)

	testCases := []testCase{
		{
			name:       "configuration",
			desc:       "Translates HCL from examples ",
			contentStr: readfile(t, "test_data/installation-docs/configuration.md"),
			g:          generator,
		},
		{
			name:       "invalid-example",
			desc:       "Does not translate an invalid example and leaves example block blank",
			contentStr: readfile(t, "test_data/installation-docs/invalid-example.md"),
			g:          generator,
		},
		{
			name:       "provider-config-only",
			desc:       "Translates standalone provider config into Pulumi config YAML",
			contentStr: readfile(t, "test_data/installation-docs/provider-config-only.md"),
			g:          generator,
		},
		{
			name:       "provider-config-with-terraform-block",
			desc:       "Renders only config commands when the example declares no resources",
			contentStr: readfile(t, "test_data/installation-docs/provider-config-with-terraform-block.md"),
			g:          generator,
		},
		{
			name:       "example-only",
			desc:       "Translates standalone example into languages",
			contentStr: readfile(t, "test_data/installation-docs/example-only.md"),
			g:          generator,
		},
	}

	for _, tt := range testCases {
		tt := tt

		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				// Currently there is a test issue in CI/test setup:
				//
				// convertViaPulumiCLI: failed to clean up temp bridge-examples.json file: The
				// process cannot access the file because it is being used by another process.
				t.Skipf("Skipping on Windows due to a test setup issue")
			}
			actual, err := translateCodeBlocks(tt.contentStr, tt.g)
			require.NoError(t, err)
			autogold.ExpectFile(t, autogold.Raw(actual))
		})
	}
}

func TestSkipSectionHeadersByContent(t *testing.T) {
	t.Parallel()
	type testCase struct {
		// The name of the test case.
		name          string
		headersToSkip []string
		input         string
		expected      string
	}

	tc := testCase{
		name:          "Skips Sections With Unwanted Headers",
		headersToSkip: []string{"Debugging Provider Output Using Logs", "Testing and Development"},
		input:         readTestFile(t, "skip-sections-by-header/input.md"),
		expected:      readTestFile(t, "skip-sections-by-header/expected.md"),
	}

	t.Run(tc.name, func(t *testing.T) {
		t.Parallel()
		actual, err := SkipSectionByHeaderContent([]byte(tc.input), func(headerText string) bool {
			for _, header := range tc.headersToSkip {
				if headerText == header {
					return true
				}
			}
			return false
		})
		require.NoError(t, err)
		assertEqualHTML(t, tc.expected, string(actual))
	})
}

func TestSkipSectionByHeaderContentPreservesFrontMatter(t *testing.T) {
	t.Parallel()
	frontMatter := "---\npage_title: \"Provider: DNSimple\"\n---\n"
	input := frontMatter + "\n# DNSimple Provider\n\nIntro.\n\n## Installation\n\nSkipped.\n\n## Example\n\nKept.\n"

	actual, err := SkipSectionByHeaderContent([]byte(input), func(headerText string) bool {
		return headerText == "Installation"
	})
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(string(actual), frontMatter),
		"front matter must survive unchanged so trimFrontMatter can remove it later; got:\n%s", actual)
	trimmed := string(trimFrontMatter(actual))
	assert.NotContains(t, trimmed, "page_title", "front matter leaked into the body after trimming")
	assert.NotContains(t, trimmed, "Skipped.", "the Installation section should be removed")
	assert.Contains(t, trimmed, "Kept.")
}

func TestSkipDefaultSectionHeaders(t *testing.T) {
	t.Parallel()
	type testCase struct {
		// The name of the test case.
		name          string
		headersToSkip []*regexp.Regexp
		input         string
		expected      string
	}

	testCases := []testCase{
		{
			name:          "Skips Sections Mentioning Logging",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## Logging",
			expected:      "",
		},
		{
			name:          "Skips Sections Mentioning Logs",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## This section talks about logs",
			expected:      "",
		},
		{
			name:          "Skips Sections About Testing",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## Testing",
			expected:      "",
		},
		{
			name:          "Skips Sections About Development",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## Development",
			expected:      "",
		},
		{
			name:          "Skips Sections About Debugging",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## Debugging",
			expected:      "",
		},
		{
			name:          "Skips Sections Talking About Terraform CLI",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## Terraform CLI",
			expected:      "",
		},
		{
			name:          "Skips Sections Talking About terraform cloud",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "### terraform cloud",
			expected:      "",
		},
		{
			name:          "Skips Sections About Delete Protection",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "### Delete Protection",
			expected:      "",
		},
		{
			name:          "Skips Sections About Contributing",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## Contributing",
			expected:      "",
		},
		{
			name:          "Does Not Skip Sections About Unicorns",
			headersToSkip: getDefaultHeadersToSkip(),
			input:         "## Unicorns",
			expected:      "## Unicorns",
		},
	}
	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			actual, err := SkipSectionByHeaderContent([]byte(tt.input), func(headerText string) bool {
				for _, header := range tt.headersToSkip {
					if header.Match([]byte(headerText)) {
						return true
					}
				}
				return false
			})
			require.NoError(t, err)
			assertEqualHTML(t, tt.expected, string(actual))
		})
	}
}

func TestRemoveEmptyExamples(t *testing.T) {
	t.Parallel()
	type testCase struct {
		name     string
		input    string
		expected string
	}

	tc := testCase{
		name:     "An empty Example Usage section is skipped",
		input:    readTestFile(t, "skip-empty-examples/input.md"),
		expected: readTestFile(t, "skip-empty-examples/expected.md"),
	}

	t.Run(tc.name, func(t *testing.T) {
		t.Parallel()
		actual, err := removeEmptySection("Example Usage", []byte(tc.input))
		require.NoError(t, err)
		assertEqualHTML(t, tc.expected, string(actual))
	})
}

// Helper func to determine if the HTML rendering is equal.
// This helps in cases where the processed Markdown is slightly different from the expected Markdown
// due to goldmark making some (insignificant to the final HTML) changes when parsing and rendering.
// We convert the expected Markdown and the actual test Markdown output to HTML and verify if they are equal.
func assertEqualHTML(t *testing.T, expected, actual string) bool {
	mdRenderer := goldmark.New()
	var expectedBuf bytes.Buffer
	err := mdRenderer.Convert([]byte(expected), &expectedBuf)
	if err != nil {
		panic(err)
	}
	var outputBuf bytes.Buffer
	err = mdRenderer.Convert([]byte(actual), &outputBuf)
	if err != nil {
		panic(err)
	}
	return assert.Equal(t, expectedBuf.String(), outputBuf.String())
}

func TestRenderConfigSetCommands(t *testing.T) {
	t.Parallel()

	str := func(sensitive bool) *schema.Schema {
		return &schema.Schema{Type: schema.TypeString, Optional: true, Sensitive: sensitive}
	}
	g := &Generator{
		pkg: tokens.NewPackageToken("simple"),
		info: tfbridge.ProviderInfo{
			Name: "simple",
			P: sdkv2.NewProvider(&schema.Provider{
				Schema: map[string]*schema.Schema{
					"auth_url":    str(false),
					"insecure":    {Type: schema.TypeBool, Optional: true},
					"max_retries": {Type: schema.TypeInt, Optional: true},
					"password":    str(true),
					"user_name":   str(false),
					"api_key":     str(false),
					"allowed_ids": {Type: schema.TypeList, Optional: true, Elem: str(false)},
					"tags":        {Type: schema.TypeMap, Optional: true, Elem: str(false)},
					// Shaped like github's app_auth: one block with a sensitive field.
					"app_auth": {Type: schema.TypeList, Optional: true, MaxItems: 1, Elem: &schema.Resource{
						Schema: map[string]*schema.Schema{
							"installation_id": str(false),
							"pem_file":        str(true),
						},
					}},
					// Shaped like docker's registry_auth: repeated blocks with a sensitive field.
					"registry_auth": {Type: schema.TypeSet, Optional: true, Elem: &schema.Resource{
						Schema: map[string]*schema.Schema{
							"address":  str(false),
							"password": str(true),
						},
					}},
					"credentials": {Type: schema.TypeList, Optional: true, MaxItems: 1, Elem: &schema.Resource{
						Schema: map[string]*schema.Schema{"token": str(false)},
					}},
				},
			}),
			Config: map[string]*tfbridge.SchemaInfo{
				"api_key":     {Name: "key", Secret: tfbridge.True()},
				"credentials": {Secret: tfbridge.True()},
			},
		},
	}

	tests := []struct {
		name     string
		hcl      string
		expected string
	}{
		{
			name: "scalars",
			hcl: `provider "simple" {
  auth_url    = "http://myauthurl:5000/v3"
  insecure    = true
  max_retries = 3
}`,
			expected: "pulumi config set simple:authUrl http://myauthurl:5000/v3\n" +
				"pulumi config set simple:insecure true\n" +
				"pulumi config set simple:maxRetries 3\n",
		},
		{
			name: "secret",
			hcl: `provider "simple" {
  user_name = "admin"
  password  = "pwd"
}`,
			expected: "pulumi config set simple:userName admin\n" +
				"pulumi config set --secret simple:password pwd\n",
		},
		{
			name:     "renamed and marked secret by info",
			hcl:      `provider "simple" { api_key = "abc" }`,
			expected: "pulumi config set --secret simple:key abc\n",
		},
		{
			name: "unconvertible values",
			hcl: `provider "simple" {
  password  = var.simple_password
  user_name = "${var.simple_user}"
  auth_url  = data.vault_generic_secret.creds.data["url"]
}`,
			expected: "pulumi config set --secret simple:password <simple_password>\n" +
				"pulumi config set simple:userName <simple_user>\n" +
				"pulumi config set simple:authUrl <value>\n",
		},
		{
			name: "list and map",
			hcl: `provider "simple" {
  allowed_ids = ["123", "456"]
  tags = {
    "team" = "infra"
  }
}`,
			expected: "pulumi config set --path 'simple:allowedIds[0]' 123\n" +
				"pulumi config set --path 'simple:allowedIds[1]' 456\n" +
				"pulumi config set --path 'simple:tags.team' infra\n",
		},
		{
			// pulumi config set --path splits on "." and "[", so such map keys must be bracketed and quoted.
			name: "map keys that aren't identifiers",
			hcl: `provider "simple" {
  tags = {
    "kubernetes.io/role" = "web"
    "a[0]"               = "x"
    "say \"hi\""         = "y"
    "it's"               = "z"
    "my-key"             = "w"
    "back\\slash"        = "b"
  }
}`,
			expected: `pulumi config set --path 'simple:tags["kubernetes.io/role"]' web` + "\n" +
				`pulumi config set --path 'simple:tags["a[0]"]' x` + "\n" +
				`pulumi config set --path 'simple:tags["say \"hi\""]' y` + "\n" +
				`pulumi config set --path 'simple:tags["it'\''s"]' z` + "\n" +
				`pulumi config set --path 'simple:tags["my-key"]' w` + "\n" +
				`pulumi config set --path 'simple:tags["back\slash"]' b` + "\n",
		},
		{
			name: "secret nested in a block",
			hcl: `provider "simple" {
  app_auth {
    installation_id = var.app_installation_id
    pem_file        = var.app_pem_file
  }
}`,
			expected: "pulumi config set --path 'simple:appAuth.installationId' <app_installation_id>\n" +
				"pulumi config set --secret --path 'simple:appAuth.pemFile' <app_pem_file>\n",
		},
		{
			name: "secret nested in repeated blocks",
			hcl: `provider "simple" {
  registry_auth {
    address = "registry-1.docker.io"
  }
  registry_auth {
    address  = "quay.io:8181"
    password = "somepass"
  }
}`,
			expected: "pulumi config set --path 'simple:registryAuths[0].address' registry-1.docker.io\n" +
				"pulumi config set --path 'simple:registryAuths[1].address' quay.io:8181\n" +
				"pulumi config set --secret --path 'simple:registryAuths[1].password' somepass\n",
		},
		{
			name: "secret nested in attribute syntax",
			hcl: `provider "simple" {
  registry_auth = [{
    address  = "quay.io:8181"
    password = "somepass"
  }]
}`,
			expected: "pulumi config set --path 'simple:registryAuths[0].address' quay.io:8181\n" +
				"pulumi config set --secret --path 'simple:registryAuths[0].password' somepass\n",
		},
		{
			name: "secret parent",
			hcl: `provider "simple" {
  credentials {
    token = "abc"
  }
}`,
			expected: "pulumi config set --secret --path 'simple:credentials.token' abc\n",
		},
		{
			name: "quoting",
			hcl: `provider "simple" {
  auth_url  = "hello world"
  user_name = "it's"
  password  = ""
}`,
			expected: "pulumi config set simple:authUrl 'hello world'\n" +
				"pulumi config set simple:userName 'it'\\''s'\n" +
				"pulumi config set --secret simple:password ''\n",
		},
		{
			name: "attributes and blocks keep source order",
			hcl: `provider "simple" {
  user_name = "admin"
  registry_auth {
    address = "registry-1.docker.io"
  }
  auth_url = "http://myauthurl:5000/v3"
  registry_auth {
    address = "quay.io:8181"
  }
  app_auth {
    pem_file        = "key.pem"
    installation_id = "123"
  }
}`,
			expected: "pulumi config set simple:userName admin\n" +
				"pulumi config set --path 'simple:registryAuths[0].address' registry-1.docker.io\n" +
				"pulumi config set --path 'simple:registryAuths[1].address' quay.io:8181\n" +
				"pulumi config set simple:authUrl http://myauthurl:5000/v3\n" +
				"pulumi config set --secret --path 'simple:appAuth.pemFile' key.pem\n" +
				"pulumi config set --path 'simple:appAuth.installationId' 123\n",
		},
		{
			name: "aliased and other providers are skipped",
			hcl: `provider "simple" {
  alias    = "west"
  auth_url = "http://west"
}

provider "other" {
  auth_url = "http://other"
}`,
			expected: "",
		},
		{
			name:     "no config",
			hcl:      `provider "simple" {}`,
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			expected := tt.expected
			if expected != "" {
				expected = "```bash\n" + expected + "```\n"
			}
			assert.Equal(t, expected, renderConfigSetCommands(providerBlockConfigLeaves(g, tt.hcl)))
		})
	}
}

func TestPulumiYAMLConfigLeaves(t *testing.T) {
	t.Parallel()

	leaves, err := pulumiYAMLConfigLeaves(`config:
    simple:authUrl:
        value: http://own
    aws:region:
        value: us-west-2
    aws:assumeRole:
        value:
            roleArn: arn:aws:iam::123:role/x
            tags:
                - infra
    aws:defaultTags:
        value:
            tags:
                kubernetes.io/role: web
`, func(key string) bool { return strings.HasPrefix(key, "simple:") })
	require.NoError(t, err)
	assert.Equal(t, "```bash\n"+
		"pulumi config set aws:region us-west-2\n"+
		"pulumi config set --path 'aws:assumeRole.roleArn' arn:aws:iam::123:role/x\n"+
		"pulumi config set --path 'aws:assumeRole.tags[0]' infra\n"+
		"pulumi config set --path 'aws:defaultTags.tags[\"kubernetes.io/role\"]' web\n"+
		"```\n", renderConfigSetCommands(leaves))
}

func TestIsEmptyProgram(t *testing.T) {
	t.Parallel()
	pkg := `package {
  baseProviderName = "terraform-provider"
}
`
	tests := []struct {
		name string
		pcl  string
		want bool
	}{
		{name: "empty", pcl: "", want: true},
		{name: "only package block", pcl: pkg, want: true},
		{name: "package block and resource", pcl: pkg + `resource "r" "simple:index:resource" {}`, want: false},
		{name: "output", pcl: `output "o" { value = 1 }`, want: false},
		{name: "config", pcl: `config "c" "string" {}`, want: false},
		{name: "local", pcl: `l = 1`, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, isEmptyProgram(tt.pcl))
		})
	}
}
