#!/usr/bin/env python3
"""
Upload consolidated packages report to Google Sheets.

Features:
- Merges similar images (rhel8/rhel9/fips/arch variants) when packages match
- Includes extracted build packages and GVS scan scope columns
- Uploads directly to Google Sheets via API with formatting
"""

import json
import re
import os
import sys
import argparse
from collections import defaultdict
from typing import Dict, List, Set, Any, Optional, Tuple

from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from google_auth_oauthlib.flow import InstalledAppFlow
from googleapiclient.discovery import build

# Google Sheets configuration
SCOPES = ['https://www.googleapis.com/auth/spreadsheets']
SPREADSHEET_ID = '1baj8NHZK8vdQAp-snoI7rfsfRREZ9_yd6NZ7Xxr6uKQ'
SHEET_NAME = 'Package Analysis'

# Default paths
REPORT_FILE = 'report.json'

# Variant patterns to normalize (order matters - more specific first)
VARIANT_PATTERNS = [
    (r'-rhel-?9', 'rhel9'),
    (r'-rhel-?8', 'rhel8'),
    (r'-fips', 'fips'),
    (r'-arm64', 'arm64'),
    (r'-amd64', 'amd64'),
    (r'-s390x', 's390x'),
    (r'-ppc64le', 'ppc64le'),
]


def get_credentials():
    """Get or refresh OAuth credentials."""
    creds = None
    token_file = 'token.json'
    credentials_file = 'credentials.json'

    if os.path.exists(token_file):
        creds = Credentials.from_authorized_user_file(token_file, SCOPES)

    if not creds or not creds.valid:
        if creds and creds.expired and creds.refresh_token:
            creds.refresh(Request())
        else:
            if not os.path.exists(credentials_file):
                print(f"Error: {credentials_file} not found.")
                print("Please download OAuth credentials from Google Cloud Console.")
                sys.exit(1)
            flow = InstalledAppFlow.from_client_secrets_file(credentials_file, SCOPES)
            creds = flow.run_local_server(port=0)
        with open(token_file, 'w') as token:
            token.write(creds.to_json())

    return creds


def normalize_image_name(name: str) -> Tuple[str, List[str]]:
    """
    Normalize image name by stripping variant suffixes.
    
    Returns: (base_name, list_of_variants)
    """
    base_name = name
    variants = []

    for pattern, variant_name in VARIANT_PATTERNS:
        if re.search(pattern, base_name, re.IGNORECASE):
            variants.append(variant_name)
            base_name = re.sub(pattern, '', base_name, flags=re.IGNORECASE)

    # Clean up any trailing hyphens or underscores
    base_name = re.sub(r'[-_]+$', '', base_name)

    return base_name, variants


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


def packages_match(pkg_set1: Set[str], pkg_set2: Set[str]) -> bool:
    """Check if two package sets are identical."""
    return pkg_set1 == pkg_set2


def derive_image_name(repo: str, dockerfile_path: str) -> str:
    """Derive image name from repo and dockerfile path."""
    if 'images/' in dockerfile_path:
        parts = dockerfile_path.split('images/')
        if len(parts) > 1:
            image_dir = parts[1].split('/')[0]
            return f"{repo.split('/')[-1]}/{image_dir}"

    return f"{repo.split('/')[-1]}/{os.path.dirname(dockerfile_path) or 'root'}"


def process_report(report_path: str) -> Tuple[List[Dict[str, Any]], Dict[str, Dict]]:
    """
    Process the analysis report and extract comprehensive package information.
    
    Returns: (list of image data dicts, mismatch lookup dict)
    """
    print(f"Loading report from {report_path}...")

    with open(report_path, 'r') as f:
        report = json.load(f)

    image_data = defaultdict(lambda: {
        'image_name': '',
        'repo': '',
        'dockerfile': '',
        'dockerfiles': set(),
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
        'vendor_only': False,
        'for_payload': False,
        'gvs_would_scan': set(),
        'extra_scan': set(),
        'build_scope': set(),
    })

    # Build mismatch lookup for GVS scan info
    mismatch_lookup = {}

    print("Processing analysis results...")

    for result in report.get('results', []):
        branch = result.get('branch', '')
        version = extract_version(branch)
        repo = result.get('repo', '')

        # Collect mismatch data for GVS scan info
        for mismatch in result.get('mismatches', []):
            key = f"{repo}:{mismatch.get('dockerfile', '')}"
            mismatch_lookup[key] = {
                'gvs_would_scan': set(mismatch.get('gvs_would_scan', []) or []),
                'extra_scan': set(mismatch.get('extra_scan', []) or []),
                'build_scope': set(mismatch.get('build_scope', []) or []),
            }

        # Process images
        for image in result.get('images', []):
            image_path = image.get('path', '')
            if not image_path:
                continue

            image_name = derive_image_name(repo, image_path)

            data = image_data[image_name]
            data['image_name'] = image_name
            data['repo'] = repo
            data['dockerfile'] = image_path
            data['dockerfiles'].add(image_path)
            data['versions'].add(version)

            # Collect all packages
            all_pkgs = image.get('all_packages', []) or []
            local_pkgs = image.get('local_packages', []) or []
            vendor_paths = image.get('vendor_paths', []) or []
            vendor_pkgs = image.get('vendor_packages', []) or []
            external_pkgs = image.get('external_packages', []) or []
            scripts = image.get('scripts_analyzed', []) or []
            build_method = image.get('build_method', '')

            for pkg in all_pkgs:
                data['all_packages'].add(pkg)

            for pkg in local_pkgs:
                data['local_packages'].add(pkg)

            for path in vendor_paths:
                data['vendor_paths'].add(path)
                upstream = extract_upstream_package(path)
                data['upstream_sources'].add(upstream)

            for pkg in vendor_pkgs:
                data['vendor_packages'].add(pkg)
                data['upstream_sources'].add(pkg)

            for pkg in external_pkgs:
                data['external_packages'].add(pkg)

            for script in scripts:
                data['scripts_analyzed'].add(script)

            if build_method:
                data['build_method'] = build_method

            if image.get('vendor_built', False):
                data['vendor_built'] = True

            if image.get('vendor_only', False):
                data['vendor_only'] = True

            # Get GVS scan info from mismatch lookup
            mismatch_key = f"{repo}:{image_path}"
            if mismatch_key in mismatch_lookup:
                mismatch_info = mismatch_lookup[mismatch_key]
                data['gvs_would_scan'].update(mismatch_info['gvs_would_scan'])
                data['extra_scan'].update(mismatch_info['extra_scan'])
                data['build_scope'].update(mismatch_info['build_scope'])

    # Compute vendor_only for images where it wasn't set
    for image_name, data in image_data.items():
        if not data['vendor_only']:
            has_vendor = len(data['vendor_paths']) > 0 or len(data['vendor_packages']) > 0
            has_local = len(data['local_packages']) > 0
            data['vendor_only'] = has_vendor and not has_local

    return list(image_data.values()), mismatch_lookup


def group_similar_images(images: List[Dict[str, Any]]) -> Dict[str, List[Dict[str, Any]]]:
    """
    Group images by their normalized base name.
    
    Returns: Dict mapping base_name to list of image variants
    """
    groups = defaultdict(list)

    for image in images:
        image_name = image['image_name']
        base_name, variants = normalize_image_name(image_name)
        image['_base_name'] = base_name
        image['_variants'] = variants
        groups[base_name].append(image)

    return dict(groups)


def should_merge_group(images: List[Dict[str, Any]]) -> bool:
    """
    Check if all images in a group have identical package sets and should be merged.
    """
    if len(images) <= 1:
        return False

    # Get the package set from the first image
    first_pkgs = images[0]['all_packages']

    # Check if all other images have the same packages
    for image in images[1:]:
        if image['all_packages'] != first_pkgs:
            return False

    return True


def merge_image_group(images: List[Dict[str, Any]]) -> Dict[str, Any]:
    """
    Merge a group of similar images into a single row.
    """
    base_image = images[0].copy()

    # Collect all variants
    all_variants = set()
    all_dockerfiles = set()
    all_versions = set()

    for image in images:
        all_variants.update(image.get('_variants', []))
        all_dockerfiles.update(image.get('dockerfiles', set()))
        all_versions.update(image.get('versions', set()))
        # Merge GVS scan info
        base_image['gvs_would_scan'].update(image.get('gvs_would_scan', set()))
        base_image['extra_scan'].update(image.get('extra_scan', set()))
        base_image['build_scope'].update(image.get('build_scope', set()))

    base_image['image_name'] = base_image['_base_name']
    base_image['variants'] = sorted(all_variants) if all_variants else ['default']
    base_image['dockerfiles'] = all_dockerfiles
    base_image['versions'] = all_versions
    base_image['merged_count'] = len(images)

    return base_image


def process_with_merging(images: List[Dict[str, Any]]) -> List[Dict[str, Any]]:
    """
    Process images with merging logic for similar variants.
    """
    groups = group_similar_images(images)
    result = []

    merged_count = 0
    for base_name, group_images in groups.items():
        if should_merge_group(group_images):
            merged = merge_image_group(group_images)
            result.append(merged)
            merged_count += 1
            if len(group_images) > 1:
                print(f"  Merged {len(group_images)} variants of '{base_name}': {[img['image_name'] for img in group_images]}")
        else:
            # Keep as separate rows
            for image in group_images:
                image['variants'] = image.get('_variants', []) or ['default']
                image['merged_count'] = 1
                result.append(image)

    print(f"Merged {merged_count} image groups")
    return result


def prepare_rows(images: List[Dict[str, Any]]) -> List[List[str]]:
    """
    Prepare rows for Google Sheets upload.
    """
    # Header row
    headers = [
        'Image Name',
        'Variants',
        'Repo',
        'Dockerfile',
        'Payload',
        'Vendor-Only',
        'Build Packages',
        'Local Packages',
        'Vendor Packages',
        'Upstream Sources',
        'GVS Would Scan',
        'Extra Scan (Unused)',
        'Build Method',
        'Versions',
        'Merged Count',
    ]

    rows = [headers]

    # Sort: vendor-only first, then by image name
    sorted_images = sorted(images, key=lambda x: (
        not x.get('vendor_only', False),
        x.get('image_name', '')
    ))

    for image in sorted_images:
        versions = sorted(image.get('versions', set()), key=lambda v: parse_version(v))

        row = [
            image.get('image_name', ''),
            ', '.join(image.get('variants', [])),
            image.get('repo', ''),
            '; '.join(sorted(image.get('dockerfiles', set()))) if len(image.get('dockerfiles', set())) > 1 else image.get('dockerfile', ''),
            'Yes' if image.get('for_payload', False) else 'No',
            'Yes' if image.get('vendor_only', False) else 'No',
            '; '.join(sorted(image.get('all_packages', set()))),
            '; '.join(sorted(image.get('local_packages', set()))),
            '; '.join(sorted(image.get('vendor_packages', set()))),
            '; '.join(sorted(image.get('upstream_sources', set()))),
            '; '.join(sorted(image.get('gvs_would_scan', set()))),
            '; '.join(sorted(image.get('extra_scan', set()))),
            image.get('build_method', ''),
            ', '.join(versions),
            str(image.get('merged_count', 1)),
        ]
        rows.append(row)

    return rows


def parse_version(v: str) -> List[int]:
    """Parse version string for sorting."""
    try:
        return [int(x) for x in v.split('.')]
    except ValueError:
        return [0]


def create_or_get_sheet(service, spreadsheet_id: str, sheet_name: str) -> int:
    """Create a new sheet or get existing one."""
    spreadsheet = service.spreadsheets().get(spreadsheetId=spreadsheet_id).execute()
    sheets = spreadsheet.get('sheets', [])

    for sheet in sheets:
        if sheet['properties']['title'] == sheet_name:
            return sheet['properties']['sheetId']

    # Create new sheet
    request = {
        'addSheet': {
            'properties': {
                'title': sheet_name
            }
        }
    }
    response = service.spreadsheets().batchUpdate(
        spreadsheetId=spreadsheet_id,
        body={'requests': [request]}
    ).execute()

    return response['replies'][0]['addSheet']['properties']['sheetId']


def upload_to_sheets(rows: List[List[str]], sheet_name: str) -> Dict:
    """Upload data to Google Sheets with formatting."""
    print("\nAuthenticating with Google Sheets...")
    creds = get_credentials()
    service = build('sheets', 'v4', credentials=creds)

    print(f"Creating/updating sheet '{sheet_name}'...")
    sheet_id = create_or_get_sheet(service, SPREADSHEET_ID, sheet_name)

    # Clear existing content
    service.spreadsheets().values().clear(
        spreadsheetId=SPREADSHEET_ID,
        range=f'{sheet_name}!A:Z'
    ).execute()

    # Transform data - add GitHub links for repo column
    transformed_rows = []
    for i, row in enumerate(rows):
        if i == 0:
            transformed_rows.append(row)
        else:
            new_row = list(row)
            # Column index 2 is 'Repo' - make it a hyperlink
            if len(new_row) > 2 and new_row[2]:
                repo = new_row[2]
                github_url = f"https://github.com/{repo}"
                new_row[2] = f'=HYPERLINK("{github_url}", "{repo}")'
            transformed_rows.append(new_row)

    body = {'values': transformed_rows}

    result = service.spreadsheets().values().update(
        spreadsheetId=SPREADSHEET_ID,
        range=f'{sheet_name}!A1',
        valueInputOption='USER_ENTERED',
        body=body
    ).execute()

    # Format header row and apply styling
    num_cols = len(rows[0]) if rows else 15
    format_requests = [
        # Header row formatting
        {
            'repeatCell': {
                'range': {
                    'sheetId': sheet_id,
                    'startRowIndex': 0,
                    'endRowIndex': 1
                },
                'cell': {
                    'userEnteredFormat': {
                        'backgroundColor': {'red': 0.2, 'green': 0.4, 'blue': 0.6},
                        'textFormat': {'bold': True, 'foregroundColor': {'red': 1, 'green': 1, 'blue': 1}},
                        'horizontalAlignment': 'CENTER'
                    }
                },
                'fields': 'userEnteredFormat(backgroundColor,textFormat,horizontalAlignment)'
            }
        },
        # Freeze header row
        {
            'updateSheetProperties': {
                'properties': {
                    'sheetId': sheet_id,
                    'gridProperties': {
                        'frozenRowCount': 1
                    }
                },
                'fields': 'gridProperties.frozenRowCount'
            }
        },
        # Auto-resize columns
        {
            'autoResizeDimensions': {
                'dimensions': {
                    'sheetId': sheet_id,
                    'dimension': 'COLUMNS',
                    'startIndex': 0,
                    'endIndex': num_cols
                }
            }
        },
        # Highlight vendor-only rows (column F = index 5)
        {
            'addConditionalFormatRule': {
                'rule': {
                    'ranges': [{
                        'sheetId': sheet_id,
                        'startRowIndex': 1,
                        'startColumnIndex': 0,
                        'endColumnIndex': num_cols
                    }],
                    'booleanRule': {
                        'condition': {
                            'type': 'CUSTOM_FORMULA',
                            'values': [{'userEnteredValue': '=$F2="Yes"'}]
                        },
                        'format': {
                            'backgroundColor': {'red': 1, 'green': 0.9, 'blue': 0.8}
                        }
                    }
                },
                'index': 0
            }
        }
    ]

    service.spreadsheets().batchUpdate(
        spreadsheetId=SPREADSHEET_ID,
        body={'requests': format_requests}
    ).execute()

    return result


def print_summary(images: List[Dict[str, Any]]) -> None:
    """Print summary statistics."""
    total = len(images)
    vendor_only = sum(1 for img in images if img.get('vendor_only', False))
    merged = sum(1 for img in images if img.get('merged_count', 1) > 1)
    with_gvs_info = sum(1 for img in images if img.get('gvs_would_scan'))

    print(f"\n{'='*60}")
    print("PACKAGE ANALYSIS REPORT SUMMARY")
    print(f"{'='*60}")
    print(f"Total images (after merging): {total}")
    print(f"Vendor-only images: {vendor_only}")
    print(f"Merged variant groups: {merged}")
    print(f"Images with GVS scan info: {with_gvs_info}")


def main():
    parser = argparse.ArgumentParser(
        description='Upload consolidated packages report to Google Sheets'
    )
    parser.add_argument(
        '-i', '--input',
        default=REPORT_FILE,
        help=f'Input JSON report file (default: {REPORT_FILE})'
    )
    parser.add_argument(
        '--sheet-name',
        default=SHEET_NAME,
        help=f'Google Sheets tab name (default: {SHEET_NAME})'
    )
    parser.add_argument(
        '--no-merge',
        action='store_true',
        help='Disable merging of similar image variants'
    )
    parser.add_argument(
        '--dry-run',
        action='store_true',
        help='Process data but do not upload to Google Sheets'
    )
    parser.add_argument(
        '-o', '--output-csv',
        help='Also save to CSV file'
    )

    args = parser.parse_args()

    if not os.path.exists(args.input):
        print(f"Error: Input file not found: {args.input}")
        sys.exit(1)

    # Process report
    images, mismatch_lookup = process_report(args.input)
    print(f"Found {len(images)} images")

    # Apply merging logic
    if not args.no_merge:
        print("\nApplying image variant merging...")
        images = process_with_merging(images)
        print(f"After merging: {len(images)} rows")

    # Prepare rows for upload
    rows = prepare_rows(images)

    # Print summary
    print_summary(images)

    # Save to CSV if requested
    if args.output_csv:
        import csv
        with open(args.output_csv, 'w', newline='') as f:
            writer = csv.writer(f)
            writer.writerows(rows)
        print(f"\nSaved to CSV: {args.output_csv}")

    # Upload to Google Sheets
    if not args.dry_run:
        result = upload_to_sheets(rows, args.sheet_name)
        print(f"\nSuccess! Updated {result.get('updatedCells')} cells")
        print(f"View your sheet: https://docs.google.com/spreadsheets/d/{SPREADSHEET_ID}")
    else:
        print("\nDry run - skipping Google Sheets upload")
        print(f"Would upload {len(rows)} rows to sheet '{args.sheet_name}'")


if __name__ == '__main__':
    main()
