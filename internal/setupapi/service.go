// Package setupapi serves the onboarding flow to the web UI: AWS SSO
// sign-in, account and role selection, EKS and bastion discovery, and
// writing kubeconfig contexts, plus switching the connected context.
//
// K-Vista only listens on a loopback address, and every request must come
// from that address: these endpoints change local files, never a cluster.
package setupapi

import (
	"context"
	"errors"
	"github.com/magnuscloud/k-vista/internal/azsignin"
	"github.com/magnuscloud/k-vista/internal/signin"
	"github.com/magnuscloud/k-vista/internal/wayfinder"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/magnuscloud/k-vista/internal/connect"
	"github.com/magnuscloud/k-vista/internal/onboard"
)

// Service holds onboarding state between requests.
type Service struct {
	Paths   onboard.Paths
	API     onboard.Factory
	Auth    *onboard.Auth
	Conn    *connect.Manager
	Log     *slog.Logger
	Tools   func(context.Context) []onboard.Tool
	Look    func(string) string
	BaseCtx context.Context
	// SigninEnv is where AWS config and SSO cache files are read for the
	// kubeconfig folder page; nil means this machine's home folder.
	SigninEnv *signin.Env
	// Tunnels asks Wayfinder to open a folder cluster's tunnel; nil means
	// the real one. WayfinderEnv is what it reads of this machine (nil:
	// the real machine).
	Tunnels      *wayfinder.Opener
	WayfinderEnv *wayfinder.Env
	tunnelMu     sync.Mutex

	mu        sync.Mutex // guards state file writes and the jobs below
	login     loginJob
	discovery discoveryJob
	lastRenew time.Time // last SSO renewal tried by checkSSO
	renewErr  error     // why it could not reach AWS, if it could not

	toolsCache []onboard.Tool
	toolsAt    time.Time

	// Azure is K-Vista's own Azure sign-in client (set in tests to a fake).
	Azure *azsignin.Client
	azMu  sync.Mutex // guards az
	az    azureState
}

type loginJob struct {
	State  string              `json:"state"` // idle, pending, done, error
	Device *onboard.DeviceAuth `json:"device,omitempty"`
	Error  string              `json:"error,omitempty"`
	cancel context.CancelFunc
}

type discoveryJob struct {
	State      string           `json:"state"` // idle, running, done, error
	Progress   onboard.Progress `json:"progress"`
	Error      string           `json:"error,omitempty"`
	StartedAt  time.Time        `json:"startedAt,omitzero"`
	FinishedAt time.Time        `json:"finishedAt,omitzero"`
	cancel     context.CancelFunc
}

// New returns a Service using the real AWS SDK and the AWS CLI's token cache.
func New(paths onboard.Paths, conn *connect.Manager, log *slog.Logger) (*Service, error) {
	api := onboard.SDK{}
	auth, err := onboard.NewAuth(api)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Service{Paths: paths, API: api, Auth: auth, Conn: conn, Log: log, Tools: onboard.CheckTools, Look: onboard.LookTool,
		BaseCtx: context.Background(), login: loginJob{State: "idle"}, discovery: discoveryJob{State: "idle"}}, nil
}

// Status is the onboarding overview the UI polls.
type Status struct {
	Tools     []onboard.Tool    `json:"tools"`
	SSO       onboard.SSOConfig `json:"sso"`
	SignedIn  bool              `json:"signedIn"`
	ExpiresAt *time.Time        `json:"expiresAt,omitempty"`
	// SSOState is none, valid, renewable or expired (see onboard.SSOState).
	SSOState onboard.SSOState `json:"ssoState"`
	// Renews: K-Vista renews the SSO token by itself until the session ends.
	Renews bool `json:"renews"`
	// RenewError says why a renewal could not be tried (AWS unreachable).
	RenewError string            `json:"renewError,omitempty"`
	Login      loginJob          `json:"login"`
	Discovery  discoveryJob      `json:"discovery"`
	Paths      map[string]string `json:"paths"`
	Accounts   int               `json:"accounts"`
	Clusters   int               `json:"clusters"`
	Configure  int               `json:"configured"`
	ScannedAt  *time.Time        `json:"scannedAt,omitempty"`
	// STS lists accounts signed in with pasted credentials.
	STS []STSStatus `json:"sts"`
	// Wayfinder: client files found, and the SSO they name (offered when
	// none is set up yet).
	Wayfinder []string           `json:"wayfinder,omitempty"`
	Suggested *onboard.SSOConfig `json:"suggestedSso,omitempty"`
}

// STSStatus describes one account's pasted credentials (never the keys).
type STSStatus struct {
	AccountID string     `json:"accountId"`
	Name      string     `json:"name"`
	Identity  string     `json:"identity"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Expired   bool       `json:"expired"`
}

func (s *Service) status(ctx context.Context, withTools bool) (*Status, error) {
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	out := &Status{SSO: st.SSO, Accounts: len(st.Accounts), Clusters: len(st.Clusters),
		Paths: map[string]string{"awsConfig": s.Paths.AWSConfig, "kubeconfig": s.Paths.Kubeconfig, "state": s.Paths.State, "tokenCache": s.Auth.CacheFile, "credentials": s.Paths.AWSCredentials}}
	for _, c := range st.Clusters {
		if c.Configured {
			out.Configure++
		}
	}
	if h := onboard.LoadWayfinder(); h != nil {
		out.Wayfinder = h.Files
		if st.SSO.StartURL == "" && h.SSO.StartURL != "" {
			sso := h.SSO
			out.Suggested = &sso
		}
	}
	out.STS = []STSStatus{}
	for _, a := range st.Accounts {
		if a.Auth == onboard.AuthSTS {
			out.STS = append(out.STS, STSStatus{AccountID: a.ID, Name: a.Name, Identity: a.Identity, ExpiresAt: a.Expires,
				Expired: a.Expires != nil && time.Now().After(*a.Expires)})
		}
	}
	if !st.ScannedAt.IsZero() {
		t := st.ScannedAt
		out.ScannedAt = &t
	}
	out.SSOState = onboard.SSONone
	if st.SSO.StartURL != "" {
		chk, renewErr := s.checkSSO(ctx, st.SSO)
		out.SSOState, out.Renews, out.SignedIn = chk.State, chk.Renews, chk.Usable()
		if renewErr != nil {
			out.RenewError = renewErr.Error()
		}
		if !chk.ExpiresAt.IsZero() {
			exp := chk.ExpiresAt
			out.ExpiresAt = &exp
		}
	}
	if withTools {
		out.Tools = s.tools(ctx)
	}
	s.mu.Lock()
	out.Login, out.Discovery = s.login, s.discovery
	s.mu.Unlock()
	return out, nil
}

// tools checks the AWS CLI and plugin, at most once every 30 seconds (it
// starts `aws --version`, and the page polls status).
func (s *Service) tools(ctx context.Context) []onboard.Tool {
	s.mu.Lock()
	if s.toolsCache != nil && time.Since(s.toolsAt) < 30*time.Second {
		t := s.toolsCache
		s.mu.Unlock()
		return t
	}
	s.mu.Unlock()
	t := s.Tools(ctx)
	s.mu.Lock()
	s.toolsCache, s.toolsAt = t, time.Now()
	s.mu.Unlock()
	return t
}

// checkSSO reports the SSO sign-in state. When the access token has run out
// but a refresh token is there, it tries one renewal (at most once a
// minute), so the page shows the truth: signed in, or expired. The renewal
// is the same IAM Identity Center call K-Vista makes whenever it uses the
// token; it changes nothing in any AWS account.
func (s *Service) checkSSO(ctx context.Context, c onboard.SSOConfig) (onboard.SSOStatus, error) {
	chk := s.Auth.Check(c)
	if chk.State != onboard.SSORenewable {
		return chk, nil
	}
	s.mu.Lock()
	if time.Since(s.lastRenew) < time.Minute {
		err := s.renewErr
		s.mu.Unlock()
		return chk, err
	}
	s.lastRenew = time.Now()
	s.mu.Unlock()

	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := s.Auth.Token(rctx, c)
	if errors.Is(err, onboard.ErrNotSignedIn) {
		err = nil // now shows as expired
	}
	s.mu.Lock()
	s.renewErr = err
	if err == nil {
		s.lastRenew = time.Time{}
	}
	s.mu.Unlock()
	if err != nil {
		s.Log.Warn("could not renew the AWS SSO sign-in", "err", err)
	}
	return s.Auth.Check(c), err
}

// StartLogin begins an SSO device sign-in and waits for it in the background.
func (s *Service) StartLogin(ctx context.Context, c onboard.SSOConfig) (*loginJob, error) {
	c.StartURL = strings.TrimSpace(c.StartURL)
	c.Region = strings.TrimSpace(c.Region)
	dev, err := s.Auth.Start(ctx, c)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	if st.SSO != c {
		// A different organisation: forget the old one's accounts and clusters.
		if st.SSO.StartURL != "" && !strings.EqualFold(st.SSO.StartURL, c.StartURL) {
			st.Accounts, st.Problems = nil, nil
		}
		st.SSO = c
		if err := onboard.SaveState(s.Paths, st); err != nil {
			return nil, err
		}
	}
	if s.login.cancel != nil {
		s.login.cancel()
	}
	jobCtx, cancel := context.WithTimeout(s.BaseCtx, time.Until(dev.ExpiresAt)+time.Minute)
	s.login = loginJob{State: "pending", Device: dev, cancel: cancel}
	go func() {
		defer cancel()
		_, err := s.Auth.Wait(jobCtx, dev)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.login.Device != dev {
			return // superseded by a newer sign-in
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				s.login = loginJob{State: "idle"}
				return
			}
			s.login = loginJob{State: "error", Error: err.Error()}
			return
		}
		s.login = loginJob{State: "done"}
		s.Log.Info("signed in to AWS SSO", "startUrl", c.StartURL)
		go s.autoConnect() // one sign-in is all it takes: list, scan, configure
	}()
	j := s.login
	return &j, nil
}

// CancelLogin stops waiting for a sign-in.
func (s *Service) CancelLogin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login.cancel != nil {
		s.login.cancel()
	}
	s.login = loginJob{State: "idle"}
}

// Logout forgets the SSO token.
func (s *Service) Logout() error {
	s.CancelLogin()
	_ = onboard.ClearTokenCache(s.Paths)
	return s.Auth.Logout()
}

// PasteSTS checks pasted credentials, stores them in the K-Vista credentials
// file and adds (or refreshes) their account, ready for discovery.
func (s *Service) PasteSTS(ctx context.Context, text, name string) (*onboard.Account, error) {
	c, err := onboard.ParseSTS(text)
	if err != nil {
		return nil, err
	}
	id, err := onboard.VerifySTS(ctx, s.API, c)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	acct := onboard.STSAccount(id, name, c)
	if old := st.Account(id.Account); old != nil {
		if old.UsesSSO() {
			return nil, errors.New("account " + id.Account + " is already connected through AWS SSO")
		}
		if strings.TrimSpace(name) == "" {
			acct.Name = old.Name
		}
		acct.Skip = false
		*old = acct
	} else {
		st.Accounts = append(st.Accounts, acct)
	}
	if err := onboard.SaveSTS(s.Paths, id.Account, c); err != nil {
		return nil, err
	}
	_ = onboard.ClearTokenCache(s.Paths)
	if err := onboard.SaveState(s.Paths, st); err != nil {
		return nil, err
	}
	s.Log.Info("added pasted AWS credentials", "account", id.Account, "identity", id.Arn)
	return &acct, nil
}

// ForgetSTS removes an account's pasted credentials, the account, and the
// clusters found in it that are not configured.
func (s *Service) ForgetSTS(accountID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return err
	}
	a := st.Account(accountID)
	if a == nil || a.Auth != onboard.AuthSTS {
		return errors.New("no pasted credentials for account " + accountID)
	}
	accounts := st.Accounts[:0]
	for _, x := range st.Accounts {
		if x.ID != accountID {
			accounts = append(accounts, x)
		}
	}
	st.Accounts = accounts
	if err := onboard.RemoveSTS(s.Paths, accountID); err != nil {
		return err
	}
	_ = onboard.ClearTokenCache(s.Paths)
	return onboard.SaveState(s.Paths, st)
}

func (s *Service) signedInState(ctx context.Context) (*onboard.State, string, error) {
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, "", err
	}
	if st.SSO.StartURL == "" {
		return nil, "", onboard.ErrNotSignedIn
	}
	tok, err := s.Auth.Token(ctx, st.SSO)
	if err != nil {
		return nil, "", err
	}
	return st, tok.AccessToken, nil
}

// Accounts lists the accounts and roles from SSO (refresh) or from the
// last listing, with the user's role choices.
func (s *Service) Accounts(ctx context.Context, refresh bool) (*onboard.State, error) {
	saved, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	if !refresh && len(saved.Accounts) > 0 {
		return saved, nil
	}
	if saved.SSO.StartURL == "" && len(saved.Accounts) > 0 {
		return saved, nil // pasted credentials only: nothing to list
	}
	st, tok, err := s.signedInState(ctx)
	if err != nil {
		return nil, err
	}
	fresh, err := onboard.ListAccounts(ctx, s.API.SSO(st.SSO.Region), tok)
	if errors.Is(err, onboard.ErrSessionExpired) {
		s.Auth.Reject()
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err = onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, a := range st.Accounts {
		known[a.ID] = true
	}
	st.Accounts = onboard.MergeAccounts(fresh, st.Accounts, nil)
	if h := onboard.LoadWayfinder(); h != nil {
		// A new account is signed in with the role Wayfinder uses for it.
		for i := range st.Accounts {
			a := &st.Accounts[i]
			if r := h.RoleFor(a.ID); r != "" && !known[a.ID] {
				for _, have := range a.Roles {
					if have == r {
						a.Role = r
					}
				}
			}
		}
	}
	if err := onboard.SaveState(s.Paths, st); err != nil {
		return nil, err
	}
	return st, nil
}

// Choice is the user's pick for one account.
type Choice struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Skip bool   `json:"skip"`
}

// SaveChoices stores role and skip choices and the regions to scan.
func (s *Service) SaveChoices(choices []Choice, regions []string) (*onboard.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	for _, c := range choices {
		a := st.Account(c.ID)
		if a == nil {
			continue
		}
		a.Skip = c.Skip
		if c.Role != "" {
			ok := false
			for _, r := range a.Roles {
				ok = ok || r == c.Role
			}
			if !ok {
				return nil, errors.New("role " + c.Role + " is not available in account " + a.Name)
			}
			a.Role = c.Role
		}
	}
	if regions != nil {
		st.Regions = cleanRegions(regions)
	}
	if err := onboard.SaveState(s.Paths, st); err != nil {
		return nil, err
	}
	return st, nil
}

func cleanRegions(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, r := range in {
		r = strings.TrimSpace(strings.ToLower(r))
		if r != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

// StartDiscovery scans the chosen accounts in the background.
func (s *Service) StartDiscovery(ctx context.Context) error {
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return err
	}
	needSSO := false
	for _, a := range st.Accounts {
		needSSO = needSSO || (!a.Skip && a.UsesSSO())
	}
	if needSSO {
		if st, _, err = s.signedInState(ctx); err != nil {
			return err
		}
	}
	if len(st.Accounts) == 0 {
		return errors.New("sign in with AWS SSO or paste credentials first")
	}
	s.mu.Lock()
	if s.discovery.State == "running" {
		s.mu.Unlock()
		return errors.New("discovery is already running")
	}
	jobCtx, cancel := context.WithTimeout(s.BaseCtx, 20*time.Minute)
	s.discovery = discoveryJob{State: "running", StartedAt: time.Now().UTC(), cancel: cancel}
	s.mu.Unlock()

	d := &onboard.Discoverer{
		API: s.API, SSO: st.SSO, Token: s.Auth.TokenFunc(st.SSO), Regions: st.Regions,
		STS:   func(id string) aws.CredentialsProvider { return onboard.STSProvider(s.Paths, id) },
		Hints: onboard.LoadWayfinder(),
		Progress: func(p onboard.Progress) {
			s.mu.Lock()
			s.discovery.Progress = p
			s.mu.Unlock()
		},
	}
	accounts := st.Accounts
	go func() {
		defer cancel()
		res, err := d.Run(jobCtx, accounts)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.discovery.FinishedAt = time.Now().UTC()
		s.discovery.cancel = nil
		if err != nil {
			if errors.Is(err, onboard.ErrSessionExpired) {
				// Keep the last inventory: a scan cut short by an expired
				// sign-in would otherwise look like "no clusters".
				s.Auth.Reject()
			}
			s.discovery.State, s.discovery.Error = "error", err.Error()
			return
		}
		if err := s.saveResult(res); err != nil {
			s.discovery.State, s.discovery.Error = "error", err.Error()
			return
		}
		if n, err := s.autoConfigure(); err != nil {
			s.Log.Warn("could not configure the clusters found", "err", err)
		} else if n > 0 {
			s.Log.Info("configured clusters automatically", "clusters", n)
		}
		go func() { _ = s.CheckClusters(nil) }()
		s.discovery.State = "done"
		s.Log.Info("EKS discovery finished", "accounts", res.AccountsScanned, "clusters", len(res.Clusters), "problems", len(res.Problems))
	}()
	return nil
}

// saveResult merges a discovery result into the state, keeping the
// configuration of clusters that are still there. Callers hold s.mu.
func (s *Service) saveResult(res *onboard.Result) error {
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return err
	}
	st.Clusters = onboard.MergeClusters(res.Clusters, st.Clusters)
	st.Problems = res.Problems
	st.ScannedAt = res.ScannedAt
	st.ScannedAccounts = res.AccountsScanned
	return onboard.SaveState(s.Paths, st)
}

// CancelDiscovery stops a running discovery.
func (s *Service) CancelDiscovery() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discovery.cancel != nil {
		s.discovery.cancel()
	}
}

// Configure writes contexts for the selected clusters.
func (s *Service) Configure(sel []onboard.Selection) ([]onboard.Configured, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	return onboard.Configure(s.Paths, st, sel, onboard.Tools{AWS: s.Look("aws"), KVista: onboard.SelfPath()})
}

// autoConnect follows a fresh SSO sign-in: it lists the accounts (keeping
// earlier role and skip choices) and scans them, and the scan configures
// every cluster it can reach. All of it is read-only on AWS.
func (s *Service) autoConnect() {
	ctx, cancel := context.WithTimeout(s.BaseCtx, 5*time.Minute)
	defer cancel()
	if _, err := s.Accounts(ctx, true); err != nil {
		s.Log.Warn("could not list accounts after sign-in", "err", err)
		return
	}
	if err := s.StartDiscovery(ctx); err != nil {
		s.Log.Warn("could not start the scan after sign-in", "err", err)
	}
}

// autoConfigure configures every discovered cluster K-Vista has a way to
// reach, with its recommended access. Callers hold s.mu. It returns how
// many clusters were newly configured.
func (s *Service) autoConfigure() (int, error) {
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return 0, err
	}
	var sel []onboard.Selection
	for _, c := range st.Clusters {
		if !c.Configured && !c.Hidden && c.Recommended != onboard.AccessUnreachable && c.Recommended != "" {
			sel = append(sel, onboard.Selection{ID: c.ID})
		}
	}
	if len(sel) == 0 {
		return 0, nil
	}
	_, err = onboard.Configure(s.Paths, st, sel, onboard.Tools{AWS: s.Look("aws"), KVista: onboard.SelfPath()})
	return len(sel), err
}

// SavedCluster is a cluster on the person's list, with its last check.
type SavedCluster struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	AccountID   string `json:"accountId"`
	AccountName string `json:"accountName"`
	Region      string `json:"region"`
	Context     string `json:"context"`
	Access      string `json:"access"`
	Bastion     string `json:"bastion,omitempty"`
	Version     string `json:"version,omitempty"`
	// Bastions are the candidates found for the cluster; BastionPinned says
	// the person chose the bastion.
	Bastions      []onboard.Bastion     `json:"bastions,omitempty"`
	BastionPinned bool                  `json:"bastionPinned,omitempty"`
	BastionName   string                `json:"bastionName,omitempty"`
	Check         *connect.ClusterCheck `json:"check,omitempty"`
}

// ClusterList is the saved list and the discovered clusters not on it.
type ClusterList struct {
	Saved     []SavedCluster `json:"saved"`
	Available []SavedCluster `json:"available"`
	SignedIn  bool           `json:"signedIn"`
	// Folder is the kubeconfig folder while it is the only source of
	// clusters. Saved and Available are empty then: AWS setup's clusters
	// are not listed or connected to until the folder is cleared.
	Folder string `json:"folder,omitempty"`
}

// Clusters lists the person's saved clusters with connection status.
func (s *Service) Clusters() (*ClusterList, error) {
	out := &ClusterList{Saved: []SavedCluster{}, Available: []SavedCluster{}}
	if s.Conn.FolderOnly() {
		out.Folder, _ = s.Conn.Folder()
		return out, nil
	}
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return nil, err
	}
	checks := s.Conn.Checks()
	for _, c := range st.Clusters {
		sc := SavedCluster{ID: c.ID, Name: c.Name, AccountID: c.AccountID, AccountName: c.AccountName, Region: c.Region,
			Context: c.Context, Access: c.Access, Bastion: c.Bastion, Version: c.Version, Bastions: c.Bastions, BastionPinned: c.BastionPinned, BastionName: c.BastionName}
		if c.Configured {
			if ck, ok := checks[c.Context]; ok {
				ck := ck
				sc.Check = &ck
			}
			out.Saved = append(out.Saved, sc)
		} else {
			sc.Access = c.Recommended
			out.Available = append(out.Available, sc)
		}
	}
	return out, nil
}

// CheckClusters tests the connection to the saved clusters (all of them when
// ids is empty). A missing sign-in is reported on each cluster instead.
func (s *Service) CheckClusters(ids []string) error {
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var contexts []string
	for _, c := range st.Clusters {
		if c.Configured && c.Context != "" && (len(want) == 0 || want[c.ID]) {
			contexts = append(contexts, c.Context)
		}
	}
	s.Conn.CheckClusters(contexts)
	return nil
}

// AddCluster puts a cluster on the list. The cluster is read from AWS
// (DescribeCluster, instance listing: both read-only) when a scan did not
// find it.
func (s *Service) AddCluster(ctx context.Context, id, accountID, region, name string) error {
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return err
	}
	if id == "" {
		name, region = strings.TrimSpace(name), strings.TrimSpace(region)
		if !clusterNameRE.MatchString(name) || !regionRE.MatchString(region) {
			return errors.New("give the cluster's exact name and its AWS region, for example eu-central-1")
		}
		id = accountID + "/" + region + "/" + name
	}
	found := false
	for _, c := range st.Clusters {
		found = found || c.ID == id
	}
	if !found {
		a := st.Account(accountID)
		if a == nil {
			return errors.New("pick one of the accounts you are signed in to")
		}
		if a.UsesSSO() {
			if st, _, err = s.signedInState(ctx); err != nil {
				return err
			}
			a = st.Account(accountID)
		}
		d := &onboard.Discoverer{API: s.API, SSO: st.SSO, Token: s.Auth.TokenFunc(st.SSO), Hints: onboard.LoadWayfinder(),
			STS: func(id string) aws.CredentialsProvider { return onboard.STSProvider(s.Paths, id) }}
		cl, err := d.DescribeOne(ctx, *a, region, name)
		if err != nil {
			return err
		}
		s.mu.Lock()
		st, err = onboard.LoadState(s.Paths)
		if err == nil {
			st.Clusters = append(st.Clusters, *cl)
			err = onboard.SaveState(s.Paths, st)
		}
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	if _, err := s.Configure([]onboard.Selection{{ID: id}}); err != nil {
		return err
	}
	s.Conn.CheckClusters(s.contextOf(id))
	return nil
}

func (s *Service) contextOf(id string) []string {
	if st, err := onboard.LoadState(s.Paths); err == nil {
		for _, c := range st.Clusters {
			if c.ID == id && c.Context != "" {
				return []string{c.Context}
			}
		}
	}
	return nil
}

// RemoveCluster takes a cluster off the list (nothing changes in AWS).
func (s *Service) RemoveCluster(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := onboard.LoadState(s.Paths)
	if err != nil {
		return err
	}
	return onboard.Unconfigure(s.Paths, st, id)
}

var (
	clusterNameRE = regexp.MustCompile(`^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$`)
	regionRE      = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
)

// WarmOnStart connects to the saved clusters when the server starts, if the
// AWS sign-in is still good, so they are ready before anyone opens a page.
func (s *Service) WarmOnStart() {
	st, err := onboard.LoadState(s.Paths)
	if err != nil || st.SSO.StartURL == "" {
		return
	}
	configured := false
	for _, c := range st.Clusters {
		configured = configured || c.Configured
	}
	if !configured {
		return
	}
	if chk, _ := s.checkSSO(s.BaseCtx, st.SSO); chk.Usable() {
		_ = s.CheckClusters(nil)
	}
}

// SaveCluster applies a cluster's access settings (direct, or SSM through
// the chosen bastion instance), then reconnects it with them.
func (s *Service) SaveCluster(id, access, bastion string) error {
	bastion = strings.TrimSpace(bastion)
	if access == onboard.AccessSSM && bastion == "" {
		return errors.New("choose a bastion host, or enter an instance ID")
	}
	ctxs := s.contextOf(id)
	if _, err := s.Configure([]onboard.Selection{{ID: id, Access: access, Bastion: bastion}}); err != nil {
		return err
	}
	for _, c := range ctxs {
		s.Conn.Reset(c)
	}
	_ = s.CheckClusters([]string{id})
	return nil
}
