// Package server holds static checks of the server stack definition.
package server

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

// Docker never publishes the host ports of a container whose networks are all
// internal (`internal: true`): the port shows as "9061/tcp" and nothing
// listens on the host. heplify-server and sip-kpi must be reachable from the
// PBX, so every service that publishes ports needs a non-internal network.
func TestPublishedPortsNeedANonInternalNetwork(t *testing.T) {
	b, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Networks map[string]struct {
			Internal bool `yaml:"internal"`
		} `yaml:"networks"`
		Services map[string]struct {
			Ports    []string `yaml:"ports"`
			Networks []string `yaml:"networks"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	published := 0
	for name, s := range c.Services {
		if len(s.Ports) == 0 {
			continue
		}
		published++
		ok := len(s.Networks) == 0 // default network is not internal
		for _, n := range s.Networks {
			if !c.Networks[n].Internal {
				ok = true
			}
		}
		if !ok {
			t.Errorf("%s publishes %v but only has internal networks %v: Docker will not publish the ports", name, s.Ports, s.Networks)
		}
	}
	if published < 3 { // caddy 80/443, heplify-server 9061, sip-kpi 9063
		t.Fatalf("only %d services publish ports; the check lost its inputs", published)
	}
}
