#!/usr/bin/env python3
"""
Update repo column in Google Sheet to be clickable GitHub links.
"""

import csv
import os
from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from google_auth_oauthlib.flow import InstalledAppFlow
from googleapiclient.discovery import build

SCOPES = ['https://www.googleapis.com/auth/spreadsheets']
SPREADSHEET_ID = '1baj8NHZK8vdQAp-snoI7rfsfRREZ9_yd6NZ7Xxr6uKQ'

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

def update_with_links():
    """Update Google Sheet with repo links."""
    creds = get_credentials()
    service = build('sheets', 'v4', credentials=creds)
    
    # Read CSV data
    data = read_csv('mismatches.csv')
    
    # Transform repo column to HYPERLINK formulas
    updated_data = []
    for i, row in enumerate(data):
        if i == 0:
            # Header row - keep as is
            updated_data.append(row)
        else:
            repo = row[0]
            github_url = f"https://github.com/{repo}"
            # Use HYPERLINK formula with display text including github.com/
            hyperlink_formula = f'=HYPERLINK("{github_url}", "github.com/{repo}")'
            updated_data.append([hyperlink_formula, row[1], row[2], row[3]])
    
    body = {'values': updated_data}
    
    result = service.spreadsheets().values().update(
        spreadsheetId=SPREADSHEET_ID,
        range='Sheet1!A1',
        valueInputOption='USER_ENTERED',  # This allows formulas to be interpreted
        body=body
    ).execute()
    
    return result

if __name__ == '__main__':
    print("Updating repo column with GitHub links...")
    result = update_with_links()
    print(f"Success! Updated {result.get('updatedCells')} cells")
    print(f"View your sheet: https://docs.google.com/spreadsheets/d/{SPREADSHEET_ID}")
