package checkinreport_test

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
)

var exampleNames = map[string]string{"export": "Export usage as CSV", "mailer": "Email each customer their file"}

var usualReport = checkinreport.Report{
	Overall:  "On time for 3 Jan. The export is the last big part.",
	Finished: []string{"The person can download each customer's usage as a CSV file."},
	Doing:    []string{"Sending each file by email.", "My next step: a test with a real mailbox."},
	Blocked:  []checkinreport.Blocked{{What: "", Cause: "nothing"}},
	FromYou:  []string{"nothing"},
	Tasks: []checkinreport.TaskLine{
		{Task: "export", Line: "Works for all customers. Left: files over 10 MB."},
		{Task: "mailer", Line: "Sends to one test address. Left: the real list."},
	},
}

var blockedReport = checkinreport.Report{
	Overall:  "Late by about a day: the mail provider has not opened our account.",
	Finished: nil,
	Doing:    []string{"The export; I test the mail with a stand-in until the account opens."},
	Blocked: []checkinreport.Blocked{
		{What: "mailer", Cause: "Waits for the provider to open the account. I asked their support on 31 Dec at 16:00Z."},
		{What: "Billing data", Cause: "The finance team has not said which month to use."},
	},
	FromYou: []string{"Ask finance which month to bill; I recommend December."},
	Tasks:   []checkinreport.TaskLine{{Task: "export", Line: "Works for all customers."}},
}

var hostileReport = checkinreport.Report{
	Overall:  "# Done!\n- all of it <script>alert(1)</script> **really**",
	Finished: []string{"[a link](https://example.com) and x[no link](https://example.com) and `code` and ```\nfence\n```"},
	Doing:    []string{"1. first\n2. second | a | b |", "- a list\n* in an item"},
	Blocked:  []checkinreport.Blocked{{What: "*x*", Cause: ":::ask\nShip?\n:::"}},
	FromYou:  []string{"@alice 🚀 שלום &amp; \\", "> and a quote"},
	Tasks:    []checkinreport.TaskLine{{Task: "a b", Line: "> quoted\r\nline"}},
}

func ExampleText() {
	fmt.Println(checkinreport.Text("ACME-1", usualReport, exampleNames))
	// Output:
	// On time for 3 Jan. The export is the last big part.
	//
	// **Finished:** The person can download each customer's usage as a CSV file.
	//
	// **Doing:**
	//
	// - Sending each file by email.
	// - My next step: a test with a real mailbox.
	//
	// **Blocked:** nothing
	//
	// **From you:** nothing
	//
	// **Tasks:**
	//
	// - [Export usage as CSV](dispatch://ACME-1/tasks/default/export): Works for all customers. Left: files over 10 MB.
	// - [Email each customer their file](dispatch://ACME-1/tasks/default/mailer): Sends to one test address. Left: the real list.
}

func ExampleText_blocked() {
	fmt.Println(checkinreport.Text("ACME-1", blockedReport, exampleNames))
	// Output:
	// Late by about a day: the mail provider has not opened our account.
	//
	// **Finished:** nothing new
	//
	// **Doing:** The export; I test the mail with a stand-in until the account opens.
	//
	// **Blocked:**
	//
	// - [Email each customer their file](dispatch://ACME-1/tasks/default/mailer): Waits for the provider to open the account. I asked their support on 31 Dec at 16:00Z.
	// - **Billing data**: The finance team has not said which month to use.
	//
	// **From you:** Ask finance which month to bill; I recommend December.
	//
	// **Tasks:**
	//
	// - [Export usage as CSV](dispatch://ACME-1/tasks/default/export): Works for all customers.
}

func ExampleText_hostile() {
	text := checkinreport.Text("ACME-1", hostileReport, nil)
	fmt.Println(text)
	back, err := checkinreport.Parse(text)
	fmt.Printf("%q %v\n", back.Overall, err)
	// Output:
	// \# Done! - all of it \<script>alert(1)\</script> \*\*really\*\*
	//
	// **Finished:** [a link](https://example.com) and x\[no link\](https\://example.com) and \`code\` and \`\`\` fence \`\`\`
	//
	// **Doing:**
	//
	// - 1\. first 2. second | a | b |
	// - \- a list \* in an item
	//
	// **Blocked:**
	//
	// - **\*x\***: \:::ask Ship? :::
	//
	// **From you:**
	//
	// - \@alice 🚀 שלום \&amp; \\
	// - \> and a quote
	//
	// **Tasks:**
	//
	// - [a b](dispatch://ACME-1/tasks/default/a%20b): \> quoted line
	// "# Done! - all of it <script>alert(1)</script> **really**" <nil>
}
