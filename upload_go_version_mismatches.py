#!/usr/bin/env python3
"""
Read a go-version JSON report, filter to CI-mismatch entries, and upload
the result to a brand-new Google Spreadsheet.

Layout: one row per (repo, OCP version).  S.No, Repo, and Core Payload are
filled only on the first row of each repo group; continuation rows (same repo,
different branch) leave those three cells blank.

Usage:
    python3 upload_go_version_mismatches.py [--input <report.json>] [--dry-run]

Options:
    --input     Path to the JSON report (default: go-version-report_now.json)
    --dry-run   Print rows to stdout instead of creating a new spreadsheet
"""

import argparse
import json
import os
from collections import defaultdict

from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from google_auth_oauthlib.flow import InstalledAppFlow
from googleapiclient.discovery import build

SCOPES = ['https://www.googleapis.com/auth/spreadsheets']
SHEET_TITLE = 'Go Version CI Mismatches'
TAB_TITLE   = 'Mismatches'

HEADER = [
    'S.No',
    'Repo',
    'Core Payload',
    'OCP Version',
    'Max Go Version',
    'CI Go Version (Actual)',
    'go.mod Version',
]


# ---------------------------------------------------------------------------
# Auth (same token.json / credentials.json as the other upload scripts)
# ---------------------------------------------------------------------------

def get_credentials():
    creds = None
    token_file       = 'token.json'
    credentials_file = 'credentials.json'

    if os.path.exists(token_file):
        creds = Credentials.from_authorized_user_file(token_file, SCOPES)

    if not creds or not creds.valid:
        if creds and creds.expired and creds.refresh_token:
            creds.refresh(Request())
        else:
            flow  = InstalledAppFlow.from_client_secrets_file(credentials_file, SCOPES)
            creds = flow.run_local_server(port=0)
        with open(token_file, 'w') as fh:
            fh.write(creds.to_json())

    return creds


# ---------------------------------------------------------------------------
# Data loading & transformation
# ---------------------------------------------------------------------------

def load_mismatches(input_file):
    """Return only entries where ci_version_match is false."""
    with open(input_file) as fh:
        data = json.load(fh)
    return [r for r in data['results'] if not r.get('ci_version_match', True)]


def group_by_repo(mismatches):
    """Group entries by repo; sort each group by OCP version numerically."""
    groups = defaultdict(list)
    for r in mismatches:
        groups[r['repo']].append(r)
    for repo in groups:
        groups[repo].sort(
            key=lambda x: [int(p) for p in x['ocp_version'].split('.')]
        )
    return groups


def _ci_go(entry):
    if entry.get('ci_config_missing'):
        return 'missing'
    return entry.get('ci_go_version') or 'N/A'


def _gomod(entry):
    if entry.get('go_mod_missing'):
        return 'missing'
    return entry.get('go_mod_version') or 'N/A'


def build_rows(groups):
    """
    Return (rows, group_spans) where:
      rows        — list-of-lists ready for Sheets upload, header first
      group_spans — list of (first_data_row_index, last_data_row_index) per
                    repo group, using 0-based indices into the data portion
                    (i.e. row 0 = first data row, not the header)
    """
    rows   = [HEADER]
    spans  = []   # (start, end) inclusive, 0-based in the data section
    serial = 0
    cursor = 0    # current data-row index (0-based, excludes header)

    for repo, entries in sorted(groups.items()):
        serial     += 1
        group_start = cursor

        for idx, entry in enumerate(entries):
            is_first = idx == 0

            # Repo label — annotate with error on whichever row errored
            if entry.get('error'):
                repo_label = repo + '  [error: ' + ' '.join(entry['error'].split()) + ']'
            else:
                repo_label = repo if is_first else ''

            rows.append([
                serial    if is_first else '',
                repo_label,
                ('Yes' if entry.get('is_payload_repo') else 'No') if is_first else '',
                entry['ocp_version'],
                entry.get('expected_go_version') or 'N/A',
                _ci_go(entry),
                _gomod(entry),
            ])
            cursor += 1

        spans.append((group_start, cursor - 1))

    return rows, spans


# ---------------------------------------------------------------------------
# Google Sheets helpers
# ---------------------------------------------------------------------------

def create_spreadsheet(service, title, tab_title):
    """Create a new spreadsheet and return (spreadsheet_id, sheet_tab_id)."""
    body = {
        'properties': {'title': title},
        'sheets':     [{'properties': {'title': tab_title}}],
    }
    resp   = service.spreadsheets().create(body=body).execute()
    ss_id  = resp['spreadsheetId']
    tab_id = resp['sheets'][0]['properties']['sheetId']
    return ss_id, tab_id


def write_rows(service, ss_id, tab_title, rows):
    body   = {'values': rows}
    result = service.spreadsheets().values().update(
        spreadsheetId=ss_id,
        range=f"'{tab_title}'!A1",
        valueInputOption='USER_ENTERED',
        body=body,
    ).execute()
    return result


def apply_formatting(service, ss_id, tab_id, spans):
    """
    Apply:
      - Header row: bold, white text, dark blue background, frozen
      - Data rows:  alternating light-blue / white per repo group
      - S.No column: centered
    spans is a list of (start, end) 0-based data-row indices (row 0 = first
    data row after the header, which is sheet row index 1).
    """
    BLUE_DARK  = {'red': 0.25, 'green': 0.52, 'blue': 0.96}
    BLUE_LIGHT = {'red': 0.90, 'green': 0.95, 'blue': 1.00}
    WHITE      = {'red': 1.00, 'green': 1.00, 'blue': 1.00}

    requests = [
        # --- Header: bold + dark blue bg + white text ---
        {
            'repeatCell': {
                'range': {'sheetId': tab_id,
                           'startRowIndex': 0, 'endRowIndex': 1},
                'cell': {
                    'userEnteredFormat': {
                        'backgroundColor': BLUE_DARK,
                        'textFormat': {'bold': True,
                                       'foregroundColor': WHITE},
                        'horizontalAlignment': 'CENTER',
                    }
                },
                'fields': 'userEnteredFormat(backgroundColor,textFormat,horizontalAlignment)',
            }
        },
        # --- Freeze header row ---
        {
            'updateSheetProperties': {
                'properties': {
                    'sheetId': tab_id,
                    'gridProperties': {'frozenRowCount': 1},
                },
                'fields': 'gridProperties.frozenRowCount',
            }
        },
        # --- S.No column: center-align for all data rows ---
        {
            'repeatCell': {
                'range': {'sheetId': tab_id,
                           'startRowIndex': 1, 'endRowIndex': 1 + sum(e - s + 1 for s, e in spans),
                           'startColumnIndex': 0, 'endColumnIndex': 1},
                'cell': {
                    'userEnteredFormat': {'horizontalAlignment': 'CENTER'}
                },
                'fields': 'userEnteredFormat.horizontalAlignment',
            }
        },
    ]

    # --- Alternating group colours (sheet row indices are 1-based for data) ---
    for group_idx, (start, end) in enumerate(spans):
        color = BLUE_LIGHT if group_idx % 2 == 0 else WHITE
        # +1 because row 0 is the header in sheet coordinates
        requests.append({
            'repeatCell': {
                'range': {
                    'sheetId':        tab_id,
                    'startRowIndex':  start + 1,
                    'endRowIndex':    end   + 2,   # exclusive
                },
                'cell': {
                    'userEnteredFormat': {'backgroundColor': color}
                },
                'fields': 'userEnteredFormat.backgroundColor',
            }
        })

    service.spreadsheets().batchUpdate(
        spreadsheetId=ss_id,
        body={'requests': requests},
    ).execute()


def auto_resize_columns(service, ss_id, tab_id, num_cols):
    """Auto-resize all columns to fit their content."""
    service.spreadsheets().batchUpdate(
        spreadsheetId=ss_id,
        body={'requests': [{
            'autoResizeDimensions': {
                'dimensions': {
                    'sheetId':    tab_id,
                    'dimension':  'COLUMNS',
                    'startIndex': 0,
                    'endIndex':   num_cols,
                }
            }
        }]},
    ).execute()


def upload(rows, spans):
    creds   = get_credentials()
    service = build('sheets', 'v4', credentials=creds)

    ss_id, tab_id = create_spreadsheet(service, SHEET_TITLE, TAB_TITLE)
    write_rows(service, ss_id, TAB_TITLE, rows)
    apply_formatting(service, ss_id, tab_id, spans)
    auto_resize_columns(service, ss_id, tab_id, len(HEADER))

    return ss_id


# ---------------------------------------------------------------------------
# Entry point
# ---------------------------------------------------------------------------

def main():
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument('--input', default='go-version-report_now.json',
                        help='Path to the go-version JSON report')
    parser.add_argument('--dry-run', action='store_true',
                        help='Print rows to stdout without creating a spreadsheet')
    args = parser.parse_args()

    print(f'Loading {args.input} ...')
    mismatches = load_mismatches(args.input)
    print(f'  CI mismatches found : {len(mismatches)}')

    groups = group_by_repo(mismatches)
    print(f'  Unique repos        : {len(groups)}')

    rows, spans = build_rows(groups)
    data_rows   = rows[1:]
    print(f'  Rows to write       : {len(data_rows)} data + 1 header')

    if args.dry_run:
        col_w = [max(len(str(r[c])) for r in rows) for c in range(len(HEADER))]
        sep   = '  | '
        print()
        for row in rows:
            print(sep.join(str(cell).ljust(col_w[i]) for i, cell in enumerate(row)))
        print(f'\n[dry-run] {len(data_rows)} data rows — no spreadsheet created.')
        return

    print('\nAuthenticating with Google ...')
    print('(A browser window will open for authorization if needed)')
    ss_id = upload(rows, spans)
    print(f'\nSuccess! New spreadsheet created.')
    print(f'View: https://docs.google.com/spreadsheets/d/{ss_id}')


if __name__ == '__main__':
    main()
