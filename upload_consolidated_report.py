#!/usr/bin/env python3
"""
Upload consolidated mismatch report to Google Sheets.
"""

import csv
import os
from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from google_auth_oauthlib.flow import InstalledAppFlow
from googleapiclient.discovery import build

SCOPES = ['https://www.googleapis.com/auth/spreadsheets']
SPREADSHEET_ID = '1baj8NHZK8vdQAp-snoI7rfsfRREZ9_yd6NZ7Xxr6uKQ'
CSV_FILE = 'consolidated_mismatch_report.csv'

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
            flow = InstalledAppFlow.from_client_secrets_file(credentials_file, SCOPES)
            creds = flow.run_local_server(port=0)
        with open(token_file, 'w') as token:
            token.write(creds.to_json())
    
    return creds

def read_csv(filepath):
    """Read CSV file and return as list of lists."""
    with open(filepath, 'r') as f:
        reader = csv.reader(f)
        return list(reader)

def create_or_get_sheet(service, spreadsheet_id, sheet_name):
    """Create a new sheet or get existing one."""
    # Get existing sheets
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

def upload_to_sheets(data, sheet_name):
    """Upload data to Google Sheets in a new tab."""
    creds = get_credentials()
    service = build('sheets', 'v4', credentials=creds)
    
    # Create or get the sheet
    sheet_id = create_or_get_sheet(service, SPREADSHEET_ID, sheet_name)
    
    # Clear existing content
    service.spreadsheets().values().clear(
        spreadsheetId=SPREADSHEET_ID,
        range=f'{sheet_name}!A:Z'
    ).execute()
    
    # Transform data - add GitHub links for repo column
    transformed_data = []
    for i, row in enumerate(data):
        if i == 0:
            # Header row
            transformed_data.append(row)
        else:
            new_row = list(row)
            # Column index 1 is 'repo' - make it a hyperlink
            if len(new_row) > 1 and new_row[1]:
                repo = new_row[1]
                github_url = f"https://github.com/{repo}"
                new_row[1] = f'=HYPERLINK("{github_url}", "github.com/{repo}")'
            transformed_data.append(new_row)
    
    body = {'values': transformed_data}
    
    result = service.spreadsheets().values().update(
        spreadsheetId=SPREADSHEET_ID,
        range=f'{sheet_name}!A1',
        valueInputOption='USER_ENTERED',
        body=body
    ).execute()
    
    # Format header row (bold, background color)
    format_requests = [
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
                        'textFormat': {'bold': True, 'foregroundColor': {'red': 1, 'green': 1, 'blue': 1}}
                    }
                },
                'fields': 'userEnteredFormat(backgroundColor,textFormat)'
            }
        },
        {
            'autoResizeDimensions': {
                'dimensions': {
                    'sheetId': sheet_id,
                    'dimension': 'COLUMNS',
                    'startIndex': 0,
                    'endIndex': len(data[0]) if data else 11
                }
            }
        }
    ]
    
    service.spreadsheets().batchUpdate(
        spreadsheetId=SPREADSHEET_ID,
        body={'requests': format_requests}
    ).execute()
    
    return result

if __name__ == '__main__':
    print(f"Reading {CSV_FILE}...")
    data = read_csv(CSV_FILE)
    print(f"Found {len(data)} rows (including header)")
    
    sheet_name = "Consolidated Report"
    print(f"\nUploading to Google Sheets (sheet: '{sheet_name}')...")
    
    result = upload_to_sheets(data, sheet_name)
    print(f"\nSuccess! Updated {result.get('updatedCells')} cells")
    print(f"View your sheet: https://docs.google.com/spreadsheets/d/{SPREADSHEET_ID}")
