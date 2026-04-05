#!/usr/bin/env python3
"""
Analyze vendor-built images from report.json and generate a focused report.
Cross-references with ocp-build-data to identify payload images.
"""

import json
import csv
import os
import yaml
import subprocess
from collections import defaultdict

OCP_BUILD_DATA_PATH = ".analysis-data/ocp-build-data"
REPORT_FILE = "report.json"
OUTPUT_CSV = "vendor_builds_report.csv"
OUTPUT_JSON = "vendor_builds_analysis.json"

def ensure_ocp_build_data():
    """Ensure ocp-build-data is cloned and available."""
    if not os.path.exists(os.path.join(OCP_BUILD_DATA_PATH, ".git")):
        print("Cloning ocp-build-data...")
        subprocess.run([
            "git", "clone", "--depth", "1",
            "https://github.com/openshift/ocp-build-data.git",
            OCP_BUILD_DATA_PATH
        ], check=True)
    return OCP_BUILD_DATA_PATH

def fetch_branch(repo_path, branch):
    """Fetch and checkout a specific branch."""
    subprocess.run(
        ["git", "fetch", "origin", f"{branch}:{branch}", "--depth", "1"],
        cwd=repo_path, capture_output=True
    )
    subprocess.run(
        ["git", "checkout", branch],
        cwd=repo_path, capture_output=True
    )

def get_payload_images():
    """Get set of payload image names from ocp-build-data."""
    ensure_ocp_build_data()
    payload_images = set()
    
    branches = ["openshift-4.18", "openshift-4.17", "openshift-4.16"]
    
    for branch in branches:
        fetch_branch(OCP_BUILD_DATA_PATH, branch)
        
        images_dir = os.path.join(OCP_BUILD_DATA_PATH, "images")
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
            except:
                continue
    
    return payload_images

def normalize_image_name(name):
    """Normalize image name for comparison."""
    name = name.replace('openshift/', '')
    name = name.replace('ose-', '')
    name = name.replace('-rhel8', '')
    name = name.replace('-rhel9', '')
    return name

def is_payload_image(image_name, payload_images):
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

def extract_version(branch):
    """Extract version number from branch name."""
    return branch.replace('openshift-', '')

def load_report():
    """Load the report.json file."""
    with open(REPORT_FILE, 'r') as f:
        return json.load(f)

def analyze_vendor_builds(report):
    """Analyze vendor-built images from the report."""
    vendor_images = defaultdict(lambda: {
        'repo': '',
        'dockerfile': '',
        'versions': set(),
        'make_targets': [],
        'vendor_paths': [],
        'vendor_packages': [],
        'upstream_packages': set()
    })
    
    # Process results for vendor-built images
    for result in report.get('results', []):
        branch = result.get('branch', '')
        version = extract_version(branch)
        repo = result.get('repo', '')
        
        for image in result.get('images', []):
            if not image.get('vendor_built', False):
                continue
            
            image_path = image.get('path', '')
            
            # Find corresponding mismatch for image name
            image_name = ''
            for mismatch in result.get('mismatches', []):
                if mismatch.get('dockerfile') == image_path:
                    image_name = mismatch.get('image_name', '')
                    break
            
            if not image_name:
                image_name = f"{repo}:{image_path}"
            
            vendor_images[image_name]['repo'] = repo
            vendor_images[image_name]['dockerfile'] = image_path
            vendor_images[image_name]['versions'].add(version)
            vendor_images[image_name]['make_targets'] = image.get('make_targets', [])
            vendor_images[image_name]['vendor_paths'] = image.get('vendor_paths', [])
            vendor_images[image_name]['vendor_packages'] = image.get('vendor_packages', [])
            
            for pkg in image.get('vendor_packages', []):
                vendor_images[image_name]['upstream_packages'].add(pkg)
    
    # Also check vendor_builds if present in report
    for vb in report.get('vendor_builds', []):
        image_name = vb.get('image_name', '')
        if image_name:
            vendor_images[image_name]['repo'] = vb.get('repo', '')
            vendor_images[image_name]['dockerfile'] = vb.get('dockerfile', '')
            vendor_images[image_name]['versions'].add(extract_version(vb.get('branch', '')))
            if vb.get('make_target'):
                vendor_images[image_name]['make_targets'].append(vb.get('make_target'))
            vendor_images[image_name]['vendor_paths'] = vb.get('vendor_paths', [])
            if vb.get('upstream_package'):
                vendor_images[image_name]['upstream_packages'].add(vb.get('upstream_package'))
    
    return vendor_images

def main():
    print("=" * 70)
    print("VENDOR-BUILT IMAGES ANALYSIS")
    print("=" * 70)
    
    # Load report
    print("\n1. Loading report.json...")
    report = load_report()
    print(f"   Total analyzed repos: {report.get('analyzed_repos', 0)}")
    print(f"   Vendor-built count: {report.get('vendor_built_count', 0)}")
    
    # Get payload images
    print("\n2. Fetching payload images from ocp-build-data...")
    payload_images = get_payload_images()
    print(f"   Found {len(payload_images)} payload images")
    
    # Analyze vendor builds
    print("\n3. Analyzing vendor-built images...")
    vendor_images = analyze_vendor_builds(report)
    print(f"   Found {len(vendor_images)} unique vendor-built images")
    
    # Classify by payload status
    payload_vendor = []
    non_payload_vendor = []
    
    for image_name, data in vendor_images.items():
        is_payload = is_payload_image(image_name, payload_images)
        versions = sorted(data['versions'], key=lambda v: [int(x) for x in v.split('.')] if v else [0])
        
        entry = {
            'image_name': image_name,
            'repo': data['repo'],
            'dockerfile': data['dockerfile'],
            'is_core_payload': 'Yes' if is_payload else 'No',
            'affected_versions': ', '.join(versions),
            'version_count': len(versions),
            'make_targets': ', '.join(data['make_targets']) if data['make_targets'] else 'N/A',
            'vendor_paths': ', '.join(data['vendor_paths'][:3]) if data['vendor_paths'] else 'N/A',
            'upstream_packages': ', '.join(data['upstream_packages']) if data['upstream_packages'] else 'N/A'
        }
        
        if is_payload:
            payload_vendor.append(entry)
        else:
            non_payload_vendor.append(entry)
    
    # Sort entries
    payload_vendor.sort(key=lambda x: x['image_name'])
    non_payload_vendor.sort(key=lambda x: x['image_name'])
    
    all_entries = payload_vendor + non_payload_vendor
    
    # Print summary
    print("\n" + "=" * 70)
    print("RESULTS")
    print("=" * 70)
    
    print(f"\n📊 SUMMARY:")
    print(f"   Total vendor-built images: {len(vendor_images)}")
    print(f"   Payload images: {len(payload_vendor)}")
    print(f"   Non-payload images: {len(non_payload_vendor)}")
    
    if payload_vendor:
        print("\n" + "-" * 70)
        print("🚨 PAYLOAD IMAGES BUILT FROM VENDOR DEPENDENCIES:")
        print("-" * 70)
        
        for i, entry in enumerate(payload_vendor, 1):
            print(f"\n{i}. {entry['image_name']}")
            print(f"   Repo: {entry['repo']}")
            print(f"   Affected versions: {entry['affected_versions']}")
            print(f"   Upstream packages: {entry['upstream_packages']}")
    
    if non_payload_vendor:
        print("\n" + "-" * 70)
        print("📋 NON-PAYLOAD IMAGES BUILT FROM VENDOR DEPENDENCIES:")
        print("-" * 70)
        
        for i, entry in enumerate(non_payload_vendor, 1):
            print(f"{i}. {entry['image_name']} ({entry['affected_versions']})")
            print(f"   Upstream: {entry['upstream_packages']}")
    
    # Write CSV report
    print(f"\n4. Writing reports...")
    
    fieldnames = [
        'image_name',
        'repo',
        'dockerfile',
        'is_core_payload',
        'affected_versions',
        'version_count',
        'make_targets',
        'vendor_paths',
        'upstream_packages'
    ]
    
    with open(OUTPUT_CSV, 'w', newline='') as f:
        writer = csv.DictWriter(f, fieldnames=fieldnames)
        writer.writeheader()
        writer.writerows(all_entries)
    
    print(f"   CSV report: {OUTPUT_CSV}")
    
    # Write JSON analysis
    analysis = {
        'total_vendor_built': len(vendor_images),
        'payload_count': len(payload_vendor),
        'non_payload_count': len(non_payload_vendor),
        'payload_images': payload_vendor,
        'non_payload_images': non_payload_vendor,
        'upstream_packages_summary': list(set(
            pkg for data in vendor_images.values() 
            for pkg in data['upstream_packages']
        ))
    }
    
    with open(OUTPUT_JSON, 'w') as f:
        json.dump(analysis, f, indent=2)
    
    print(f"   JSON analysis: {OUTPUT_JSON}")
    
    print(f"\n✅ Vendor-built images analysis complete!")
    
    return all_entries

if __name__ == '__main__':
    main()
