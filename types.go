package main

// ImageConfig represents an image definition from ocp-build-data
type ImageConfig struct {
	Name           string `yaml:"name" json:"name"`
	Dockerfile     string `json:"dockerfile"`
	SourceRepo     string `json:"source_repo"`
	SourceRepoWeb  string `json:"source_repo_web"`
	BranchPattern  string `json:"branch_pattern"`
	ForPayload     bool   `yaml:"for_payload" json:"for_payload"`
	ForRelease     bool   `yaml:"for_release" json:"for_release"`
	ConfigFile     string `json:"config_file"`
	BuilderStream  string `json:"builder_stream,omitempty"`
	PayloadName    string `json:"payload_name,omitempty"`
}

// OCPBuildDataContent is the structure of images/*.yml files
type OCPBuildDataContent struct {
	Name        string `yaml:"name"`
	PayloadName string `yaml:"payload_name"`
	ForPayload  bool   `yaml:"for_payload"`
	ForRelease  bool   `yaml:"for_release"`
	Content     struct {
		Source struct {
			Dockerfile string `yaml:"dockerfile"`
			Git        struct {
				URL    string `yaml:"url"`
				Web    string `yaml:"web"`
				Branch struct {
					Target string `yaml:"target"`
				} `yaml:"branch"`
			} `yaml:"git"`
		} `yaml:"source"`
	} `yaml:"content"`
	From struct {
		Builder []struct {
			Stream string `yaml:"stream"`
		} `yaml:"builder"`
	} `yaml:"from"`
}

// RepoImages groups images by source repository
type RepoImages struct {
	Repo     string        `json:"repo"`
	RepoWeb  string        `json:"repo_web"`
	Images   []ImageConfig `json:"images"`
	Branches []string      `json:"branches"`
}

// DockerfileAnalysis contains parsed Dockerfile information
type DockerfileAnalysis struct {
	Path             string   `json:"path"`
	BuildCommands    []string `json:"build_commands"`
	BuildScope       []string `json:"build_scope"`
	MakeTargets      []string `json:"make_targets"`
	CopyPaths        []string `json:"copy_paths"`
	FromStages       []string `json:"from_stages"`
	IsMultiStage     bool     `json:"is_multi_stage"`
	VendorBuilt      bool     `json:"vendor_built"`
	VendorOnly       bool     `json:"vendor_only"`
	VendorPaths      []string `json:"vendor_paths"`
	VendorPackages   []string `json:"vendor_packages"`
	AllPackages      []string `json:"all_packages"`
	LocalPackages    []string `json:"local_packages"`
	ExternalPackages []string `json:"external_packages"`
	ScriptsAnalyzed  []string `json:"scripts_analyzed"`
	BuildMethod      string   `json:"build_method"`
}

// RepoAnalysis contains analysis of a source repository
type RepoAnalysis struct {
	Repo         string   `json:"repo"`
	Branch       string   `json:"branch"`
	GoModules    []string `json:"go_modules"`
	MainPackages []string `json:"main_packages"`
	ClonePath    string   `json:"-"`
}

// ImageMismatch represents a detected mismatch between Dockerfile and GVS scope
type ImageMismatch struct {
	ImageName      string   `json:"image_name"`
	Dockerfile     string   `json:"dockerfile"`
	BuildScope     []string `json:"build_scope"`
	GVSWouldScan   []string `json:"gvs_would_scan"`
	ExtraScan      []string `json:"extra_scan"`
	MismatchReason string   `json:"mismatch_reason"`
	VendorBuilt    bool     `json:"vendor_built"`
	VendorOnly     bool     `json:"vendor_only"`
	VendorPaths    []string `json:"vendor_paths,omitempty"`
	VendorPackages []string `json:"vendor_packages,omitempty"`
}

// VendorBuildInfo represents an image built from vendor dependencies
type VendorBuildInfo struct {
	ImageName       string   `json:"image_name"`
	Repo            string   `json:"repo"`
	Branch          string   `json:"branch"`
	Dockerfile      string   `json:"dockerfile"`
	MakeTarget      string   `json:"make_target"`
	VendorPaths     []string `json:"vendor_paths"`
	UpstreamPackage string   `json:"upstream_package"`
	ForPayload      bool     `json:"for_payload"`
	VendorOnly      bool     `json:"vendor_only"`
}

// AnalysisResult is the final output for a repository
type AnalysisResult struct {
	Repo             string               `json:"repo"`
	Branch           string               `json:"branch"`
	Images           []DockerfileAnalysis `json:"images"`
	GVSScope         RepoAnalysis         `json:"gvs_scope"`
	MismatchDetected bool                 `json:"mismatch_detected"`
	Mismatches       []ImageMismatch      `json:"mismatches"`
}

// FullReport contains all analysis results
type FullReport struct {
	OCPBuildDataBranch string            `json:"ocp_build_data_branch"`
	TotalImages        int               `json:"total_images"`
	CandidateRepos     int               `json:"candidate_repos"`
	AnalyzedRepos      int               `json:"analyzed_repos"`
	MismatchCount      int               `json:"mismatch_count"`
	VendorBuiltCount   int               `json:"vendor_built_count"`
	Results            []AnalysisResult  `json:"results"`
	VendorBuilds       []VendorBuildInfo `json:"vendor_builds,omitempty"`
}

// GoVersionResult holds the Go version check outcome for a single repo+branch
type GoVersionResult struct {
	Repo                  string `json:"repo"`
	// Branch is the actual source repo branch cloned and checked (e.g. "release-4.14")
	Branch                string `json:"branch"`
	// OCPVersion is the ocp-build-data context this repo was found in (e.g. "4.12")
	OCPVersion            string `json:"ocp_version"`
	// IsPayloadRepo is true when at least one image from this repo has for_payload: true
	// in ocp-build-data for the given OCP version.
	IsPayloadRepo         bool     `json:"is_payload_repo"`
	// PayloadImages lists the ocp-build-data image names from this repo that are
	// flagged for_payload: true (e.g. ["ose-cluster-network-operator"]).
	PayloadImages         []string `json:"payload_images,omitempty"`
	ExpectedGoVersion     string   `json:"expected_go_version"`
	CIGoVersion           string `json:"ci_go_version,omitempty"`
	GoModVersion          string `json:"go_mod_version,omitempty"`
	GoModToolchain        string `json:"go_mod_toolchain,omitempty"`
	CIConfigMissing       bool   `json:"ci_config_missing,omitempty"`
	GoModMissing          bool   `json:"go_mod_missing,omitempty"`
	CIVersionMatch        bool   `json:"ci_version_match"`
	GoModVersionMatch     bool   `json:"go_mod_version_match"`
	Error                 string `json:"error,omitempty"`
}

// GoVersionReport is the top-level output for the go-version-check mode
type GoVersionReport struct {
	TotalRepos          int               `json:"total_repos"`
	CIMatchCount        int               `json:"ci_match_count"`
	CIMismatchCount     int               `json:"ci_mismatch_count"`
	GoModMatchCount     int               `json:"go_mod_match_count"`
	GoModMismatchCount  int               `json:"go_mod_mismatch_count"`
	MissingCICount      int               `json:"missing_ci_count"`
	MissingGoModCount   int               `json:"missing_go_mod_count"`
	Results             []GoVersionResult `json:"results"`
}

// BuildRootResult holds the build-root tag extraction outcome for a single component+branch
type BuildRootResult struct {
	Repo       string `json:"repo"`
	Component  string `json:"component"`
	Branch     string `json:"branch"`
	OCPVersion string `json:"ocp_version"`
	Tag        string `json:"tag"`
	TagSource  string `json:"tag_source"` // "ci-operator.yaml" or "release-repo"
	Error      string `json:"error,omitempty"`
}

// BuildRootReport is the top-level output for the build-root-check mode
type BuildRootReport struct {
	TotalComponents int               `json:"total_components"`
	FromCIOperator  int               `json:"from_ci_operator"`
	FromReleaseRepo int               `json:"from_release_repo"`
	Missing         int               `json:"missing"`
	TagMap          map[string]string `json:"tag_map"`
	Results         []BuildRootResult `json:"results"`
}

// StreamsCheckResult holds the outcome for a single component+OCP version in --streams-check mode.
// The comparison is between the Go version from streams.yml (ART builder) and the CI Go version.
type StreamsCheckResult struct {
	Repo                 string `json:"repo"`
	Component            string `json:"component"`
	PayloadName          string `json:"payload_name,omitempty"`
	Branch               string `json:"branch"`
	OCPVersion           string `json:"ocp_version"`
	BuilderStream        string `json:"builder_stream,omitempty"`
	StreamsGoVersion     string `json:"streams_go_version,omitempty"`
	ReleaseRepoGoVersion string `json:"release_repo_go_version,omitempty"` // from openshift/release ci-operator config
	CIOperatorGoVersion  string `json:"ci_operator_go_version,omitempty"`  // from source repo .ci-operator.yaml
	CIGoVersion          string `json:"ci_go_version,omitempty"`           // effective version used for comparison (release repo takes precedence)
	GoModVersion         string `json:"go_mod_version,omitempty"`
	GoModToolchain       string `json:"go_mod_toolchain,omitempty"`
	MaxGoVersion         string `json:"max_go_version,omitempty"`
	CIConfigMissing      bool   `json:"ci_config_missing,omitempty"`
	GoModMissing         bool   `json:"go_mod_missing,omitempty"`
	CIVersionConflict    bool   `json:"ci_version_conflict,omitempty"` // true when release repo and .ci-operator.yaml disagree
	Mismatch             bool   `json:"mismatch"`
	Error                string `json:"error,omitempty"`
}

// StreamsCheckReport is the top-level output for the --streams-check mode
type StreamsCheckReport struct {
	TotalComponents        int                  `json:"total_components"`
	MismatchCount          int                  `json:"mismatch_count"`
	MatchCount             int                  `json:"match_count"`
	MissingCICount         int                  `json:"missing_ci_count"`
	CIVersionConflictCount int                  `json:"ci_version_conflict_count"`
	ErrorCount             int                  `json:"error_count"`
	Results                []StreamsCheckResult `json:"results"`
}
