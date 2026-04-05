# Dockerfile Entry Point Analyzer

A tool to analyze OpenShift repositories and detect cases where Dockerfiles build only a subset of the codebase, but vulnerability scanners (like GVS) would scan the entire repository.

## Problem Statement

In large repositories like `openshift/installer`, there are multiple Dockerfiles that build different components:
- `images/installer/Dockerfile.ci` - builds the main `openshift-install` binary
- `images/infrastructure-providers/Dockerfile` - builds only terraform providers (`make -C terraform`)

When a vulnerability scanner like GVS analyzes the repository, it finds ALL main packages and scans them. This leads to:
- **False positives**: CVEs reported for code not included in specific images
- **Wasted analysis**: Scanning irrelevant code paths

## How It Works

1. **Clone ocp-build-data**: Uses OpenShift's build metadata repository as the source of truth for image definitions
2. **Parse image configs**: Extracts Dockerfile paths and source repos from `images/*.yml` files
3. **Identify candidates**: Finds repos with 2+ different Dockerfiles (potential for mismatch)
4. **Clone source repos**: Shallow clones candidate repositories
5. **Analyze Dockerfiles**: Parses RUN commands to determine build scope (`make -C`, `go build`, etc.)
6. **Find entry points**: Runs `go list` to find all main packages
7. **Detect mismatches**: Compares Dockerfile build scope vs full entry point list

## Installation

```bash
go build -o dockerfile-analyzer .
```

## Usage

### List candidate repos (no cloning)

```bash
./dockerfile-analyzer --branch=4.17 --list-only
```

### Analyze a specific repo

```bash
./dockerfile-analyzer --branch=4.17 --repo=openshift/installer --verbose
```

### Full analysis across all branches

```bash
./dockerfile-analyzer --branches=4.12,4.13,4.14,4.15,4.16,4.17,4.18,4.19,4.20 --output=report.json
```

### CLI Options

| Flag | Description | Default |
|------|-------------|---------|
| `--workdir` | Working directory for cloned repos | `/tmp/dockerfile-analysis` |
| `--branches` | Comma-separated OCP versions | `4.12,4.13,...,4.20` |
| `--branch` | Analyze only a specific branch | (all branches) |
| `--repo` | Analyze only a specific repo | (all candidates) |
| `--output` | Output file for JSON report | stdout |
| `--verbose` | Enable verbose output | false |
| `--skip-clone` | Use existing clones | false |
| `--list-only` | Only list candidates, don't analyze | false |

## Output Format

```json
{
  "total_images": 50,
  "candidate_repos": 27,
  "analyzed_repos": 27,
  "mismatch_count": 5,
  "results": [
    {
      "repo": "openshift/installer",
      "branch": "openshift-4.17",
      "images": [...],
      "gvs_scope": {
        "go_modules": [".", "cluster-api/..."],
        "main_packages": ["cmd/openshift-install", "cmd/node-joiner", ...]
      },
      "mismatch_detected": true,
      "mismatches": [
        {
          "image_name": "installer-terraform-providers",
          "dockerfile": "images/infrastructure-providers/Dockerfile",
          "build_scope": ["terraform"],
          "gvs_would_scan": ["cmd/openshift-install", "cmd/node-joiner", ...],
          "extra_scan": ["cmd/openshift-install", "cmd/node-joiner"],
          "mismatch_reason": "Dockerfile builds only: make -C terraform"
        }
      ]
    }
  ]
}
```

## Detection Patterns

The analyzer detects these build scope patterns in Dockerfiles:

| Pattern | Example | Indicates |
|---------|---------|-----------|
| `make -C <dir>` | `make -C terraform` | Subdir-only build |
| `cd <dir> && go build` | `cd cmd/foo && go build` | Single binary |
| `go build <path>` | `go build ./cmd/installer` | Specific package |
| `./hack/*.sh` | `./hack/build.sh` | Script-controlled build |

## Requirements

- Go 1.22+
- Git

## License

Apache 2.0
