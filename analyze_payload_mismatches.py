#!/usr/bin/env python3
"""
Analyze mismatched images from report.json and identify which are core payload images
by cross-referencing with ocp-build-data repository.
"""

import json
import os
import yaml
import subprocess
from pathlib import Path
from collections import defaultdict

OCP_BUILD_DATA_PATH = ".analysis-data/ocp-build-data"
REPORT_FILE = "report.json"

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

def get_payload_images(repo_path, branch):
    """Parse ocp-build-data and return all images with for_payload: true."""
    fetch_branch(repo_path, branch)
    
    images_dir = os.path.join(repo_path, "images")
    payload_images = {}
    
    for filename in os.listdir(images_dir):
        if not filename.endswith(".yml"):
            continue
        
        filepath = os.path.join(images_dir, filename)
        try:
            with open(filepath, 'r') as f:
                data = yaml.safe_load(f)
            
            if data and data.get('for_payload', False):
                name = data.get('name', filename.replace('.yml', ''))
                payload_images[name] = {
                    'config_file': filename,
                    'for_payload': True,
                    'for_release': data.get('for_release', False),
                    'distgit_key': data.get('distgit', {}).get('component', name) if isinstance(data.get('distgit'), dict) else name
                }
        except Exception as e:
            continue
    
    return payload_images

def load_report():
    """Load the report.json file."""
    with open(REPORT_FILE, 'r') as f:
        return json.load(f)

def extract_mismatched_images(report):
    """Extract all mismatched image names from the report."""
    mismatched = defaultdict(list)
    
    for result in report.get('results', []):
        if not result.get('mismatch_detected'):
            continue
        
        branch = result.get('branch', '')
        for mismatch in result.get('mismatches', []):
            image_name = mismatch.get('image_name', '')
            if image_name:
                mismatched[image_name].append({
                    'branch': branch,
                    'repo': result.get('repo', ''),
                    'dockerfile': mismatch.get('dockerfile', ''),
                    'build_scope': mismatch.get('build_scope', []),
                    'extra_scan': mismatch.get('extra_scan', []),
                    'mismatch_reason': mismatch.get('mismatch_reason', '')
                })
    
    return mismatched

def normalize_image_name(name):
    """Normalize image name for comparison."""
    # Remove common prefixes
    name = name.replace('openshift/', '')
    name = name.replace('ose-', '')
    name = name.replace('-rhel8', '')
    name = name.replace('-rhel9', '')
    return name

def main():
    print("=" * 70)
    print("PAYLOAD IMAGE MISMATCH ANALYSIS")
    print("=" * 70)
    
    # Load report
    print("\n1. Loading report.json...")
    report = load_report()
    print(f"   Total analyzed repos: {report.get('analyzed_repos', 0)}")
    print(f"   Total mismatches: {report.get('mismatch_count', 0)}")
    
    # Extract mismatched images
    print("\n2. Extracting mismatched images...")
    mismatched_images = extract_mismatched_images(report)
    print(f"   Unique mismatched image names: {len(mismatched_images)}")
    
    # Get payload images from ocp-build-data (use latest branch)
    print("\n3. Fetching payload images from ocp-build-data...")
    repo_path = ensure_ocp_build_data()
    
    # Check multiple branches to get comprehensive payload list
    branches_to_check = ["openshift-4.18", "openshift-4.17", "openshift-4.16"]
    all_payload_images = {}
    
    for branch in branches_to_check:
        print(f"   Checking branch: {branch}")
        try:
            payload_imgs = get_payload_images(repo_path, branch)
            all_payload_images.update(payload_imgs)
        except Exception as e:
            print(f"   Warning: Could not check {branch}: {e}")
    
    print(f"   Total unique payload images found: {len(all_payload_images)}")
    
    # Cross-reference mismatched images with payload images
    print("\n4. Cross-referencing mismatched images with payload list...")
    
    payload_mismatches = []
    non_payload_mismatches = []
    
    for image_name, occurrences in mismatched_images.items():
        # Check if this image is in payload list
        is_payload = False
        matched_payload_name = None
        
        # Direct match
        if image_name in all_payload_images:
            is_payload = True
            matched_payload_name = image_name
        else:
            # Try normalized matching
            norm_name = normalize_image_name(image_name)
            for payload_name in all_payload_images.keys():
                if normalize_image_name(payload_name) == norm_name:
                    is_payload = True
                    matched_payload_name = payload_name
                    break
                # Also try partial matching
                if norm_name in payload_name or payload_name in image_name:
                    is_payload = True
                    matched_payload_name = payload_name
                    break
        
        if is_payload:
            payload_mismatches.append({
                'image_name': image_name,
                'matched_payload': matched_payload_name,
                'occurrences': occurrences
            })
        else:
            non_payload_mismatches.append({
                'image_name': image_name,
                'occurrences': occurrences
            })
    
    # Print results
    print("\n" + "=" * 70)
    print("RESULTS")
    print("=" * 70)
    
    print(f"\n📊 SUMMARY:")
    print(f"   Total unique mismatched images: {len(mismatched_images)}")
    print(f"   Payload images with mismatches: {len(payload_mismatches)}")
    print(f"   Non-payload images with mismatches: {len(non_payload_mismatches)}")
    
    # Count total mismatch occurrences for payload images
    total_payload_occurrences = sum(len(m['occurrences']) for m in payload_mismatches)
    print(f"   Total payload mismatch occurrences (across branches): {total_payload_occurrences}")
    
    print("\n" + "-" * 70)
    print("🚨 PAYLOAD IMAGES WITH ENTRY POINT MISMATCHES:")
    print("-" * 70)
    
    if payload_mismatches:
        for i, pm in enumerate(sorted(payload_mismatches, key=lambda x: x['image_name']), 1):
            print(f"\n{i}. {pm['image_name']}")
            branches = sorted(set(occ['branch'] for occ in pm['occurrences']))
            print(f"   Affected branches: {', '.join(branches)}")
            # Show details from first occurrence
            occ = pm['occurrences'][0]
            print(f"   Repo: {occ['repo']}")
            print(f"   Dockerfile: {occ['dockerfile']}")
            if occ['build_scope']:
                print(f"   Build scope: {', '.join(occ['build_scope'])}")
            if occ['extra_scan']:
                extra = occ['extra_scan'][:3]
                if len(occ['extra_scan']) > 3:
                    extra.append(f"... and {len(occ['extra_scan']) - 3} more")
                print(f"   Extra scan paths: {', '.join(extra)}")
    else:
        print("   No payload images found with mismatches!")
    
    print("\n" + "-" * 70)
    print("📋 NON-PAYLOAD IMAGES WITH MISMATCHES:")
    print("-" * 70)
    
    if non_payload_mismatches:
        for i, npm in enumerate(sorted(non_payload_mismatches, key=lambda x: x['image_name']), 1):
            branches = sorted(set(occ['branch'] for occ in npm['occurrences']))
            print(f"{i}. {npm['image_name']} ({', '.join(branches)})")
    else:
        print("   No non-payload images found with mismatches!")
    
    # Create summary JSON
    summary = {
        'total_mismatched_images': len(mismatched_images),
        'payload_mismatches_count': len(payload_mismatches),
        'non_payload_mismatches_count': len(non_payload_mismatches),
        'total_payload_occurrences': total_payload_occurrences,
        'payload_images_with_mismatches': [
            {
                'image_name': pm['image_name'],
                'branches': sorted(set(occ['branch'] for occ in pm['occurrences'])),
                'repo': pm['occurrences'][0]['repo'],
                'dockerfile': pm['occurrences'][0]['dockerfile']
            }
            for pm in sorted(payload_mismatches, key=lambda x: x['image_name'])
        ],
        'non_payload_images': [npm['image_name'] for npm in sorted(non_payload_mismatches, key=lambda x: x['image_name'])]
    }
    
    with open('payload_mismatch_analysis.json', 'w') as f:
        json.dump(summary, f, indent=2)
    
    print(f"\n✅ Detailed analysis saved to: payload_mismatch_analysis.json")

if __name__ == '__main__':
    main()
