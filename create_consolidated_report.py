#!/usr/bin/env python3
"""
Create a consolidated report with payload status and affected versions.
"""

import json
import csv
import os
import yaml
import subprocess
from collections import defaultdict

OCP_BUILD_DATA_PATH = ".analysis-data/ocp-build-data"
REPORT_FILE = "report.json"
OUTPUT_CSV = "consolidated_mismatch_report.csv"

def get_payload_images():
    """Get set of payload image names from ocp-build-data."""
    payload_images = set()
    
    # Check multiple branches
    branches = ["openshift-4.18", "openshift-4.17", "openshift-4.16"]
    
    for branch in branches:
        subprocess.run(
            ["git", "fetch", "origin", f"{branch}:{branch}", "--depth", "1"],
            cwd=OCP_BUILD_DATA_PATH, capture_output=True
        )
        subprocess.run(
            ["git", "checkout", branch],
            cwd=OCP_BUILD_DATA_PATH, capture_output=True
        )
        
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
    # Direct match
    if image_name in payload_images:
        return True
    
    # Try normalized matching
    norm_name = normalize_image_name(image_name)
    for payload_name in payload_images:
        if normalize_image_name(payload_name) == norm_name:
            return True
        if norm_name in payload_name or payload_name in image_name:
            return True
    
    return False

def extract_version(branch):
    """Extract version number from branch name (e.g., openshift-4.17 -> 4.17)."""
    return branch.replace('openshift-', '')

def main():
    print("Loading report.json...")
    with open(REPORT_FILE, 'r') as f:
        report = json.load(f)
    
    print("Fetching payload images from ocp-build-data...")
    payload_images = get_payload_images()
    print(f"Found {len(payload_images)} payload images")
    
    # Group mismatches by image name to consolidate versions
    image_data = defaultdict(lambda: {
        'repo': '',
        'dockerfile': '',
        'versions': set(),
        'build_scope': [],
        'extra_scan_count': 0,
        'mismatch_reason': '',
        'vendor_built': False,
        'vendor_packages': []
    })
    
    print("Processing mismatches...")
    for result in report.get('results', []):
        if not result.get('mismatch_detected'):
            continue
        
        branch = result.get('branch', '')
        version = extract_version(branch)
        repo = result.get('repo', '')
        
        for mismatch in result.get('mismatches', []):
            image_name = mismatch.get('image_name', '')
            if not image_name:
                continue
            
            image_data[image_name]['repo'] = repo
            image_data[image_name]['dockerfile'] = mismatch.get('dockerfile', '')
            image_data[image_name]['versions'].add(version)
            image_data[image_name]['build_scope'] = mismatch.get('build_scope', [])
            image_data[image_name]['extra_scan_count'] = len(mismatch.get('extra_scan', []))
            image_data[image_name]['mismatch_reason'] = mismatch.get('mismatch_reason', '')
            
            # Track vendor-built status
            if mismatch.get('vendor_built', False):
                image_data[image_name]['vendor_built'] = True
                image_data[image_name]['vendor_packages'] = mismatch.get('vendor_packages', [])
    
    # Create consolidated report
    print(f"Creating consolidated report: {OUTPUT_CSV}")
    
    rows = []
    for image_name, data in sorted(image_data.items()):
        is_payload = is_payload_image(image_name, payload_images)
        versions = sorted(data['versions'], key=lambda v: [int(x) for x in v.split('.')])
        
        rows.append({
            'image_name': image_name,
            'repo': data['repo'],
            'dockerfile': data['dockerfile'],
            'is_core_payload': 'Yes' if is_payload else 'No',
            'affected_versions': ', '.join(versions),
            'version_count': len(versions),
            'build_scope': ', '.join(data['build_scope']) if data['build_scope'] else 'N/A',
            'extra_packages_scanned': data['extra_scan_count'],
            'vendor_built': 'Yes' if data['vendor_built'] else 'No',
            'vendor_packages': ', '.join(data['vendor_packages']) if data['vendor_packages'] else 'N/A',
            'mismatch_reason': data['mismatch_reason']
        })
    
    # Sort: payload images first, then by image name
    rows.sort(key=lambda x: (x['is_core_payload'] != 'Yes', x['image_name']))
    
    # Write CSV
    fieldnames = [
        'image_name', 
        'repo', 
        'dockerfile', 
        'is_core_payload', 
        'affected_versions',
        'version_count',
        'build_scope',
        'extra_packages_scanned',
        'vendor_built',
        'vendor_packages',
        'mismatch_reason'
    ]
    
    with open(OUTPUT_CSV, 'w', newline='') as f:
        writer = csv.DictWriter(f, fieldnames=fieldnames)
        writer.writeheader()
        writer.writerows(rows)
    
    # Print summary
    payload_count = sum(1 for r in rows if r['is_core_payload'] == 'Yes')
    non_payload_count = len(rows) - payload_count
    vendor_built_count = sum(1 for r in rows if r['vendor_built'] == 'Yes')
    
    print(f"\n{'='*70}")
    print("CONSOLIDATED REPORT SUMMARY")
    print(f"{'='*70}")
    print(f"Total unique images with mismatches: {len(rows)}")
    print(f"Core payload images: {payload_count}")
    print(f"Non-payload images: {non_payload_count}")
    print(f"Vendor-built images: {vendor_built_count}")
    print(f"\nReport saved to: {OUTPUT_CSV}")
    
    # Also print the table
    print(f"\n{'='*70}")
    print("CONSOLIDATED MISMATCH REPORT")
    print(f"{'='*70}")
    print(f"\n{'Image Name':<50} {'Payload':<10} {'Vendor':<10} {'Versions':<25}")
    print("-" * 95)
    
    for row in rows:
        print(f"{row['image_name']:<50} {row['is_core_payload']:<10} {row['vendor_built']:<10} {row['affected_versions']:<25}")
    
    return rows

if __name__ == '__main__':
    main()
