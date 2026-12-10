// Command gen-sip-pcap writes the synthetic SIP trace fixture
// (tests/fixtures/sip/trace.pcap). Test tooling only.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/pumper/monitoring/internal/testutil/siptrace"
)

func main() {
	out := flag.String("o", "tests/fixtures/sip/trace.pcap", "output")
	n := flag.Int("calls", 20, "calls")
	flag.Parse()
	msgs, c := siptrace.Build(time.Now().UTC().Truncate(time.Second), *n)
	f, err := os.Create(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	if err := siptrace.WritePcap(f, msgs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(len(msgs), "messages", c)
}
