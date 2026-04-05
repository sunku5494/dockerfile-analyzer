#!/usr/bin/env python3
"""
Upload mismatches.csv data to Google Sheets using OAuth authentication.
"""

import csv
import os
from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from google_auth_oauthlib.flow import InstalledAppFlow
from googleapiclient.discovery import build

SCOPES = ['https://www.googleapis.com/auth/spreadsheets']
SPREADSHEET_ID = '1baj8NHZK8vdQAp-snoI7rfsfRREZ9_yd6NZ7Xxr6uKQ'
RANGE_NAME = 'Sheet1!A1'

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

def upload_to_sheets(data):
    """Upload data to Google Sheets."""
    creds = get_credentials()
    service = build('sheets', 'v4', credentials=creds)
    
    body = {'values': data}
    
    result = service.spreadsheets().values().update(
        spreadsheetId=SPREADSHEET_ID,
        range=RANGE_NAME,
        valueInputOption='RAW',
        body=body
    ).execute()
    
    return result

if __name__ == '__main__':
    print("Reading CSV data...")
    data = read_csv('mismatches.csv')
    print(f"Found {len(data)} rows (including header)")
    
    print("\nAuthenticating with Google...")
    print("(A browser window will open for authorization if needed)")
    
    result = upload_to_sheets(data)
    print(f"\nSuccess! Updated {result.get('updatedCells')} cells")
    print(f"View your sheet: https://docs.google.com/spreadsheets/d/{SPREADSHEET_ID}")
