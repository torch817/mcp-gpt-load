// Package policy implements the MCP-side authorization model.
//
// These roles are enforced by this server only. GPT Load sees one shared
// AUTH_KEY and does not know which MCP role called: the upstream audit trail
// cannot attribute an action to an MCP actor.
package policy

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/config"
)

// Denial is a policy refusal with a stable code.
type Denial struct {
	Code    string
	Message string
}

func (d *Denial) Error() string { return d.Code + ": " + d.Message }

func deny(code, format string, args ...any) *Denial {
	return &Denial{Code: code, Message: fmt.Sprintf(format, args...)}
}

type Policy struct {
	role            config.Role
	allowUnapproved bool
	allowedTargets  []string
	deniedTargets   []string
	allowedNets     []*net.IPNet
	deniedNets      []*net.IPNet
	allowedHosts    []string
	deniedHosts     []string
}

func New(cfg config.PolicyConfig) (*Policy, error) {
	if !cfg.Role.Valid() {
		return nil, fmt.Errorf("invalid role %q", cfg.Role)
	}
	p := &Policy{role: cfg.Role, allowUnapproved: cfg.AllowUnapprovedApply}
	var err error
	if p.allowedNets, p.allowedHosts, err = parsePatterns(cfg.AllowedProbeTargets); err != nil {
		return nil, fmt.Errorf("allowed_probe_targets: %w", err)
	}
	if p.deniedNets, p.deniedHosts, err = parsePatterns(cfg.DenyProbeTargets); err != nil {
		return nil, fmt.Errorf("deny_probe_targets: %w", err)
	}
	return p, nil
}

func parsePatterns(patterns []string) ([]*net.IPNet, []string, error) {
	var nets []*net.IPNet
	var hosts []string
	for _, raw := range patterns {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			continue
		}
		if _, n, err := net.ParseCIDR(pattern); err == nil {
			nets = append(nets, n)
			continue
		}
		if ip := net.ParseIP(pattern); ip != nil {
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		hosts = append(hosts, strings.ToLower(strings.TrimPrefix(pattern, ".")))
	}
	return nets, hosts, nil
}

func (p *Policy) Role() config.Role { return p.role }

// AllowUnapprovedApply reports whether the config itself delegates apply
// consent (headless automation mode).
func (p *Policy) AllowUnapprovedApply() bool { return p.allowUnapproved }

func rank(r config.Role) int {
	switch r {
	case config.RoleObserver:
		return 1
	case config.RoleOperator:
		return 2
	case config.RoleAdmin:
		return 3
	case config.RoleSecretOperator:
		return 4
	}
	return 0
}

func scopeRank(s compat.Scope) int {
	switch s {
	case compat.ScopeObserver:
		return 1
	case compat.ScopeOperator:
		return 2
	case compat.ScopeAdmin:
		return 3
	case compat.ScopeSecret:
		return 4
	}
	return 99
}

// AuthorizeRole checks only the configured role against an operation's scope.
//
// It exists for handlers that must refuse an under-privileged caller before a
// preflight read of the target, so a denied call causes no upstream traffic.
// It is not a substitute for Authorize: every upstream call still passes the
// full role-and-version gate in prepare.
func (p *Policy) AuthorizeRole(op compat.Operation) error {
	if op.Internal != "" && op.Retired {
		return deny("RETIRED_ROUTE", "%s is retired in %s", op.ID, compat.Release)
	}
	if rank(p.role) < scopeRank(op.Scope) {
		return deny("ROLE_DENIED", "role %s cannot run %s (requires %s)", p.role, op.ID, op.Scope)
	}
	return nil
}

// Authorize checks the role and the upstream version state.
//
// version == compat.VersionUnknown/Missing blocks every write, probe and
// secret operation; reads remain available because they are validated against
// the declared response shapes and cannot corrupt upstream state.
func (p *Policy) Authorize(op compat.Operation, version compat.VersionStatus) error {
	if err := p.AuthorizeRole(op); err != nil {
		return err
	}
	if op.Effect != compat.EffectRead && version != compat.VersionSupported {
		return deny("UPSTREAM_VERSION_UNVERIFIED",
			"upstream version is %s; writes/probes/secrets are blocked until the route table is re-audited for that release",
			version)
	}
	return nil
}

// AuthorizeApply checks whether a change set may be applied without a recorded
// operator approval.
func (p *Policy) AuthorizeApply() error {
	if p.allowUnapproved {
		return nil
	}
	return deny("APPROVAL_REQUIRED",
		"change set requires an operator approval recorded on this host (gpt-load-mcp approve <plan-id>) or policy.allow_unapproved_apply")
}

// CheckTarget validates a URL that GPT Load will dial on our behalf (proxy URL,
// proxy test URL, group base URL, discovery target). Metadata endpoints are
// always denied; loopback and private addresses are denied unless explicitly
// allowed by policy.
func (p *Policy) CheckTarget(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return deny("TARGET_INVALID", "not an absolute URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
		return deny("TARGET_SCHEME", "scheme %q is not allowed for outbound targets", scheme)
	}
	host := u.Hostname()
	if host == "" {
		return deny("TARGET_INVALID", "URL has no host")
	}
	// A trailing dot is an absolute-DNS spelling of the same name; compare the
	// name without it so `metadata.google.internal.` cannot slip past the exact
	// metadata check.
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "metadata.google.internal" || lower == "metadata" {
		return deny("TARGET_METADATA", "cloud metadata endpoints are always denied")
	}
	if ip := literalIP(host); ip != nil {
		return p.checkIP(ip)
	}
	for _, d := range p.deniedHosts {
		if lower == d || strings.HasSuffix(lower, "."+d) {
			return deny("TARGET_DENIED", "host %q is denied by policy", host)
		}
	}
	for _, a := range p.allowedHosts {
		if lower == a || strings.HasSuffix(lower, "."+a) {
			return nil
		}
	}
	// Public hostnames are allowed by default. Name resolution is not performed
	// here: a resolver that answers with a private address is a known gap (see
	// docs/security.md).
	return nil
}

// literalIP reports the address carried by a URL host without any DNS query:
// canonical IPv4/IPv6, an IPv6 zone identifier, and the legacy inet_aton forms
// (one to four decimal/octal/hex parts) that a libc resolver may accept. It
// deliberately does not resolve names; a public name that answers with a
// private address remains the documented upstream residual.
func literalIP(host string) net.IP {
	host = strings.TrimSuffix(host, ".")
	if zone := strings.IndexByte(host, '%'); zone >= 0 {
		if ip := net.ParseIP(host[:zone]); ip != nil {
			return ip
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip
	}
	return parseLegacyIPv4(host)
}

// parseLegacyIPv4 implements the address-only subset of inet_aton: one to four
// dot-separated parts, each decimal, 0x-hex or 0-octal, where the last part
// fills the remaining bytes. Pure function; no resolution, no I/O.
func parseLegacyIPv4(host string) net.IP {
	parts := strings.Split(host, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return nil
	}
	var values [4]uint64
	for i, part := range parts {
		value, ok := parseInetPart(part)
		if !ok {
			return nil
		}
		values[i] = value
	}
	switch len(parts) {
	case 1:
		if values[0] > 0xffffffff {
			return nil
		}
		return net.IPv4(byte(values[0]>>24), byte(values[0]>>16), byte(values[0]>>8), byte(values[0]))
	case 2:
		if values[0] > 0xff || values[1] > 0xffffff {
			return nil
		}
		return net.IPv4(byte(values[0]), byte(values[1]>>16), byte(values[1]>>8), byte(values[1]))
	case 3:
		if values[0] > 0xff || values[1] > 0xff || values[2] > 0xffff {
			return nil
		}
		return net.IPv4(byte(values[0]), byte(values[1]), byte(values[2]>>8), byte(values[2]))
	default:
		if values[0] > 0xff || values[1] > 0xff || values[2] > 0xff || values[3] > 0xff {
			return nil
		}
		return net.IPv4(byte(values[0]), byte(values[1]), byte(values[2]), byte(values[3]))
	}
}

func parseInetPart(part string) (uint64, bool) {
	base := 10
	switch {
	case len(part) > 2 && (part[:2] == "0x" || part[:2] == "0X"):
		base, part = 16, part[2:]
	case len(part) > 1 && part[0] == '0':
		base, part = 8, part[1:]
	}
	if part == "" {
		return 0, false
	}
	value, err := strconv.ParseUint(part, base, 32)
	if err != nil {
		return 0, false
	}
	return value, true
}

func (p *Policy) checkIP(ip net.IP) error {
	if isMetadata(ip) {
		return deny("TARGET_METADATA", "cloud metadata addresses are always denied")
	}
	for _, n := range p.deniedNets {
		if n.Contains(ip) {
			return deny("TARGET_DENIED", "address %s is denied by policy", ip)
		}
	}
	for _, n := range p.allowedNets {
		if n.Contains(ip) {
			return nil
		}
	}
	if isLinkLocal(ip) {
		return deny("TARGET_LINKLOCAL", "link-local address %s requires an explicit allow rule", ip)
	}
	if isPrivate(ip) || ip.IsLoopback() || ip.IsUnspecified() {
		return deny("TARGET_PRIVATE", "address %s requires an explicit allowed_probe_targets entry", ip)
	}
	return nil
}

func isMetadata(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		return v4.Equal(net.IPv4(169, 254, 169, 254))
	}
	return ip.Equal(net.ParseIP("fd00:ec2::254"))
}

func isLinkLocal(ip net.IP) bool { return ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() }

func isPrivate(ip net.IP) bool {
	for _, block := range privateBlocks {
		if block.Contains(ip) {
			return true
		}
	}
	return false
}

var privateBlocks = func() []*net.IPNet {
	var out []*net.IPNet
	for _, cidr := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"} {
		_, n, _ := net.ParseCIDR(cidr)
		out = append(out, n)
	}
	return out
}()

// CapabilitySet is the effective, honest description of what this server will
// let the current role do against a given upstream version.
type CapabilitySet struct {
	Read     bool `json:"read"`
	Write    bool `json:"write"`
	Destruct bool `json:"destructive"`
	Probe    bool `json:"external_probe"`
	Secrets  bool `json:"secrets"`
}

func (p *Policy) Capabilities(version compat.VersionStatus) CapabilitySet {
	supported := version == compat.VersionSupported
	r := rank(p.role)
	return CapabilitySet{
		Read:     r >= 1,
		Write:    supported && r >= 2,
		Destruct: supported && r >= 3,
		Probe:    supported && r >= 2,
		Secrets:  supported && r >= 4,
	}
}
