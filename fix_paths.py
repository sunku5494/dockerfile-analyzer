#!/usr/bin/env python3
"""
Replace absolute paths with relative paths in report.json.
Converts paths like:
  /home/vsunku/cve_remediatin/dockerfile-analyzer/.analysis-data/repos/openshift_kubernetes-autoscaler/release-4.12/cluster-autoscaler
To:
  openshift_kubernetes-autoscaler/release-4.12/cluster-autoscaler
"""

import json
import re

def fix_path(path: str) -> str:
    """Convert absolute path to relative path starting from repo name."""
    # Pattern to match the absolute path prefix up to and including 'repos/'
    pattern = r'.*/\.analysis-data/repos/'
    return re.sub(pattern, '', path)

def fix_paths_in_obj(obj):
    """Recursively fix paths in a JSON object."""
    if isinstance(obj, str):
        if '/.analysis-data/repos/' in obj:
            return fix_path(obj)
        return obj
    elif isinstance(obj, list):
        return [fix_paths_in_obj(item) for item in obj]
    elif isinstance(obj, dict):
        return {key: fix_paths_in_obj(value) for key, value in obj.items()}
    else:
        return obj

def main():
    input_file = 'report.json'
    
    print(f"Reading {input_file}...")
    with open(input_file, 'r') as f:
        data = json.load(f)
    
    print("Fixing absolute paths...")
    fixed_data = fix_paths_in_obj(data)
    
    print(f"Writing back to {input_file}...")
    with open(input_file, 'w') as f:
        json.dump(fixed_data, f, indent=2)
    
    print("Done!")

if __name__ == '__main__':
    main()
