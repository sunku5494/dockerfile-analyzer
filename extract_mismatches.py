#!/usr/bin/env python3
"""
Extract mismatch data from report.json and generate a CSV for Google Sheets import.
"""

import json
import csv

def extract_mismatches(report_path: str, output_path: str) -> int:
    """
    Extract image_name, dockerfile, repo, branch from entries with mismatch_detected=true.
    
    Returns the number of rows extracted.
    """
    with open(report_path, 'r') as f:
        data = json.load(f)
    
    rows = []
    for result in data.get('results', []):
        if not result.get('mismatch_detected'):
            continue
        
        repo = result.get('repo', '')
        branch = result.get('branch', '')
        mismatches = result.get('mismatches', []) or []
        
        for mismatch in mismatches:
            image_name = mismatch.get('image_name', '')
            dockerfile = mismatch.get('dockerfile', '')
            rows.append({
                'repo': repo,
                'branch': branch,
                'image_name': image_name,
                'dockerfile': dockerfile
            })
    
    with open(output_path, 'w', newline='') as f:
        writer = csv.DictWriter(f, fieldnames=['repo', 'branch', 'image_name', 'dockerfile'])
        writer.writeheader()
        writer.writerows(rows)
    
    return len(rows)

if __name__ == '__main__':
    report_file = 'report.json'
    output_file = 'mismatches.csv'
    
    count = extract_mismatches(report_file, output_file)
    print(f"Extracted {count} mismatch entries to {output_file}")
