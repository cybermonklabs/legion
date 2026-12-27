"""The role read's unavailable interval over a broken connection."""
EDIT = [("roles.ts", """      this.forgetPage(mailbox);
      mailbox.read = undefined;
      mailbox.answeredFrom = undefined;
      mailbox.owed = true;
    }
  }
""", """      this.forgetPage(mailbox);
      mailbox.read = undefined;
      mailbox.retry = undefined;
      mailbox.answeredFrom = undefined;
      mailbox.owed = true;
    }
  }
""")]
FAULTS = [
    {"check": "ts-v-role-retention", "case": "role unavailable, connection broken", "named": "one that asks for the role page again at the reconnect, before the unavailable answer's interval ends", "edits": EDIT, "test": "roles-retention", "rows": r"\(role unavailable, connection broken\)"},
    {"check": "ts-v-role-retention", "case": "role unavailable, interval ends after a break", "named": "one whose pause drops the unavailable answer's interval", "edits": EDIT, "test": "roles-mailboxes", "rows": "interval that ends after a break"},
]
UNPLANTED, UNTESTED = [], []
