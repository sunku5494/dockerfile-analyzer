#!/usr/bin/env python3
"""
Analyze build packages from Dockerfile analysis results.

This script generates a consolidated report of all Go packages required to build
container images, categorized by:
- Local packages (./cmd, ./pkg, ./internal, ./api)
- Vendor packages (vendor/*)
- External packages (non-local, non-vendor)

It processes the JSON output from the dockerfile-analyzer tool and generates
a comprehensive CSV report.
"""

import json
import csv
import os
import sys
import argparse
import yaml
import subprocess
from collections import defaultdict
from typing import Dict, List, Set, Any, Optional

# Default paths
OCP_BUILD_DATA_PATH = ".analysis-data/ocp-build-data"
REPORT_FILE = "report.json"
OUTPUT_CSV = "build_packages_report.csv"


def get_payload_images(ocp_build_data_path: str) -> Set[str]:
    """Get set of payload image names from ocp-build-data."""
    payload_images = set()

    if not os.path.isdir(ocp_build_data_path):
        print(f"Warning: ocp-build-data not found at {ocp_build_data_path}")
        return payload_images

    branches = ["openshift-4.19", "openshift-4.18", "openshift-4.17", "openshift-4.16"]

    for branch in branches:
        try:
            subprocess.run(
                ["git", "fetch", "origin", f"{branch}:{branch}", "--depth", "1"],
                cwd=ocp_build_data_path, capture_output=True
            )
            subprocess.run(
                ["git", "checkout", branch],
                cwd=ocp_build_data_path, capture_output=True
            )

            images_dir = os.path.join(ocp_build_data_path, "images")
            if not os.path.isdir(images_dir):
                continue

            for filename in os.listdir(images_dir):
                if not filename.endswith(".yml"):
                    continue

                filepath = os.path.join(images_dir, filename)
                try:
                    with open(filepath, 'r') as f:
                        data = yaml.safe_load(f)

                    if data and data.get('for_payload', False):
                        name = data.get('name', filename.replace('.yml', ''))
                        payload_images.add(name)
                except Exception:
                    continue
        except Exception:
            continue

    return payload_images


def normalize_image_name(name: str) -> str:
    """Normalize image name for comparison."""
    name = name.replace('openshift/', '')
    name = name.replace('ose-', '')
    name = name.replace('-rhel8', '')
    name = name.replace('-rhel9', '')
    return name


def is_payload_image(image_name: str, payload_images: Set[str]) -> bool:
    """Check if an image is a payload image."""
    if image_name in payload_images:
        return True

    norm_name = normalize_image_name(image_name)
    for payload_name in payload_images:
        if normalize_image_name(payload_name) == norm_name:
            return True
        if norm_name in payload_name or payload_name in image_name:
            return True

    return False


def extract_version(branch: str) -> str:
    """Extract version number from branch name."""
    return branch.replace('openshift-', '')


def extract_upstream_package(vendor_path: str) -> str:
    """Extract upstream package name from vendor path."""
    vendor_path = vendor_path.lstrip('./')
    if vendor_path.startswith('vendor/'):
        vendor_path = vendor_path[7:]

    parts = vendor_path.split('/')
    if len(parts) >= 2:
        return f"{parts[0]}/{parts[1]}"
    return vendor_path


def categorize_packages(packages: List[str]) -> Dict[str, List[str]]:
    """Categorize packages into local, vendor, and external."""
    result = {
        'local': [],
        'vendor': [],
        'external': []
    }

    for pkg in packages:
        clean_pkg = pkg.lstrip('./')

        if clean_pkg.startswith('vendor/'):
            result['vendor'].append(pkg)
        elif clean_pkg.startswith(('cmd/', 'pkg/', 'internal/', 'api/')):
            result['local'].append(pkg)
        elif pkg not in ['./...', '...']:
            result['external'].append(pkg)

    return result


def process_report(report_path: str, ocp_build_data_path: Optional[str] = None) -> List[Dict[str, Any]]:
    """Process the analysis report and extract package information."""
    print(f"Loading report from {report_path}...")

    with open(report_path, 'r') as f:
        report = json.load(f)

    payload_images = set()
    if ocp_build_data_path:
        print(f"Fetching payload images from {ocp_build_data_path}...")
        payload_images = get_payload_images(ocp_build_data_path)
        print(f"Found {len(payload_images)} payload images")

    image_data = defaultdict(lambda: {
        'repo': '',
        'dockerfile': '',
        'versions': set(),
        'all_packages': set(),
        'local_packages': set(),
        'vendor_packages': set(),
        'vendor_paths': set(),
        'external_packages': set(),
        'upstream_sources': set(),
        'build_method': '',
        'scripts_analyzed': set(),
        'vendor_built': False,
        'vendor_only': False
    })

    print("Processing analysis results...")

    for result in report.get('results', []):
        branch = result.get('branch', '')
        version = extract_version(branch)
        repo = result.get('repo', '')

        for image in result.get('images', []):
            image_path = image.get('path', '')
            if not image_path:
                continue

            image_name = derive_image_name(repo, image_path)

            image_data[image_name]['repo'] = repo
            image_data[image_name]['dockerfile'] = image_path
            image_data[image_name]['versions'].add(version)

            # Collect all packages
            all_pkgs = image.get('all_packages', []) or []
            local_pkgs = image.get('local_packages', []) or []
            vendor_paths = image.get('vendor_paths', []) or []
            vendor_pkgs = image.get('vendor_packages', []) or []
            external_pkgs = image.get('external_packages', []) or []
            scripts = image.get('scripts_analyzed', []) or []
            build_method = image.get('build_method', '')

            for pkg in all_pkgs:
                image_data[image_name]['all_packages'].add(pkg)

            for pkg in local_pkgs:
                image_data[image_name]['local_packages'].add(pkg)

            for path in vendor_paths:
                image_data[image_name]['vendor_paths'].add(path)
                upstream = extract_upstream_package(path)
                image_data[image_name]['upstream_sources'].add(upstream)

            for pkg in vendor_pkgs:
                image_data[image_name]['vendor_packages'].add(pkg)
                image_data[image_name]['upstream_sources'].add(pkg)

            for pkg in external_pkgs:
                image_data[image_name]['external_packages'].add(pkg)

            for script in scripts:
                image_data[image_name]['scripts_analyzed'].add(script)

            if build_method:
                image_data[image_name]['build_method'] = build_method

            if image.get('vendor_built', False):
                image_data[image_name]['vendor_built'] = True

            if image.get('vendor_only', False):
                image_data[image_name]['vendor_only'] = True

    # Compute vendor_only for images where it wasn't set (fallback logic)
    for image_name, data in image_data.items():
        if not data['vendor_only']:
            has_vendor = len(data['vendor_paths']) > 0 or len(data['vendor_packages']) > 0
            has_local = len(data['local_packages']) > 0
            data['vendor_only'] = has_vendor and not has_local

    return prepare_rows(image_data, payload_images)


def derive_image_name(repo: str, dockerfile_path: str) -> str:
    """Derive image name from repo and dockerfile path."""
    if 'images/' in dockerfile_path:
        parts = dockerfile_path.split('images/')
        if len(parts) > 1:
            image_dir = parts[1].split('/')[0]
            return f"{repo.split('/')[-1]}/{image_dir}"

    return f"{repo.split('/')[-1]}/{os.path.dirname(dockerfile_path) or 'root'}"


def prepare_rows(image_data: Dict[str, Any], payload_images: Set[str]) -> List[Dict[str, Any]]:
    """Prepare rows for CSV output."""
    rows = []

    for image_name, data in sorted(image_data.items()):
        is_payload = is_payload_image(image_name, payload_images)

        versions = sorted(data['versions'], key=lambda v: parse_version(v))

        rows.append({
            'image_name': image_name,
            'repo': data['repo'],
            'dockerfile': data['dockerfile'],
            'is_payload': 'Yes' if is_payload else 'No',
            'local_packages': '; '.join(sorted(data['local_packages'])) if data['local_packages'] else '',
            'vendor_packages': '; '.join(sorted(data['vendor_packages'])) if data['vendor_packages'] else '',
            'vendor_paths': '; '.join(sorted(data['vendor_paths'])) if data['vendor_paths'] else '',
            'upstream_sources': '; '.join(sorted(data['upstream_sources'])) if data['upstream_sources'] else '',
            'external_packages': '; '.join(sorted(data['external_packages'])) if data['external_packages'] else '',
            'build_method': data['build_method'],
            'scripts_analyzed': '; '.join(sorted(data['scripts_analyzed'])) if data['scripts_analyzed'] else '',
            'affected_versions': ', '.join(versions) if versions else 'N/A',
            'vendor_built': 'Yes' if data['vendor_built'] else 'No',
            'vendor_only': 'Yes' if data['vendor_only'] else 'No',
            'total_packages': len(data['all_packages']),
            'local_count': len(data['local_packages']),
            'vendor_count': len(data['vendor_packages']),
            'external_count': len(data['external_packages'])
        })

    # Sort: payload first, then vendor-only first, then by vendor count
    rows.sort(key=lambda x: (x['is_payload'] != 'Yes', x['vendor_only'] != 'Yes', -x['vendor_count'], x['image_name']))

    return rows


def parse_version(v: str) -> List[int]:
    """Parse version string for sorting."""
    try:
        return [int(x) for x in v.split('.')]
    except ValueError:
        return [0]


def write_csv(rows: List[Dict[str, Any]], output_path: str) -> None:
    """Write rows to CSV file."""
    fieldnames = [
        'image_name',
        'repo',
        'dockerfile',
        'is_payload',
        'vendor_built',
        'vendor_only',
        'local_packages',
        'vendor_packages',
        'upstream_sources',
        'external_packages',
        'build_method',
        'affected_versions',
        'total_packages',
        'local_count',
        'vendor_count',
        'external_count',
        'vendor_paths',
        'scripts_analyzed'
    ]

    with open(output_path, 'w', newline='') as f:
        writer = csv.DictWriter(f, fieldnames=fieldnames)
        writer.writeheader()
        writer.writerows(rows)

    print(f"Report saved to: {output_path}")


def print_summary(rows: List[Dict[str, Any]]) -> None:
    """Print summary statistics."""
    payload_count = sum(1 for r in rows if r['is_payload'] == 'Yes')
    vendor_built_count = sum(1 for r in rows if r['vendor_built'] == 'Yes')
    vendor_only_count = sum(1 for r in rows if r['vendor_only'] == 'Yes')
    vendor_only_payload = sum(1 for r in rows if r['vendor_only'] == 'Yes' and r['is_payload'] == 'Yes')
    total_vendor_pkgs = sum(r['vendor_count'] for r in rows)
    total_local_pkgs = sum(r['local_count'] for r in rows)

    print(f"\n{'='*70}")
    print("BUILD PACKAGES REPORT SUMMARY")
    print(f"{'='*70}")
    print(f"Total images analyzed: {len(rows)}")
    print(f"Payload images: {payload_count}")
    print(f"Vendor-built images: {vendor_built_count}")
    print(f"Vendor-only images (no local src): {vendor_only_count}")
    print(f"  - Payload + vendor-only: {vendor_only_payload}")
    print(f"Total vendor packages: {total_vendor_pkgs}")
    print(f"Total local packages: {total_local_pkgs}")


def print_table(rows: List[Dict[str, Any]], limit: int = 50) -> None:
    """Print a formatted table of results."""
    print(f"\n{'='*115}")
    print("TOP IMAGES BY VENDOR PACKAGES")
    print(f"{'='*115}")
    print(f"\n{'Image Name':<45} {'Payload':<8} {'V-Only':<8} {'Vendor':<8} {'Local':<8} {'Build Method':<15}")
    print("-" * 115)

    for row in rows[:limit]:
        print(f"{row['image_name']:<45} {row['is_payload']:<8} {row['vendor_only']:<8} "
              f"{row['vendor_count']:<8} {row['local_count']:<8} {row['build_method']:<15}")

    if len(rows) > limit:
        print(f"\n... and {len(rows) - limit} more images")


def main():
    parser = argparse.ArgumentParser(
        description='Analyze build packages from Dockerfile analysis results'
    )
    parser.add_argument(
        '-i', '--input',
        default=REPORT_FILE,
        help=f'Input JSON report file (default: {REPORT_FILE})'
    )
    parser.add_argument(
        '-o', '--output',
        default=OUTPUT_CSV,
        help=f'Output CSV file (default: {OUTPUT_CSV})'
    )
    parser.add_argument(
        '--ocp-build-data',
        default=OCP_BUILD_DATA_PATH,
        help=f'Path to ocp-build-data repo (default: {OCP_BUILD_DATA_PATH})'
    )
    parser.add_argument(
        '--no-payload-check',
        action='store_true',
        help='Skip payload image checking'
    )
    parser.add_argument(
        '-q', '--quiet',
        action='store_true',
        help='Suppress detailed output'
    )

    args = parser.parse_args()

    if not os.path.exists(args.input):
        print(f"Error: Input file not found: {args.input}")
        sys.exit(1)

    ocp_path = None if args.no_payload_check else args.ocp_build_data

    rows = process_report(args.input, ocp_path)

    if not rows:
        print("No package data found in report")
        sys.exit(0)

    write_csv(rows, args.output)

    if not args.quiet:
        print_summary(rows)
        print_table(rows)


if __name__ == '__main__':
    main()
