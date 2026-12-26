package cli

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"cria/internal/hubcache"
	"cria/internal/remote"
	"cria/internal/serve"
)

// remoteSynopsis is the command line this subcommand refuses back at.
const remoteSynopsis = "cria remote [token|launchd|systemd]"

// remote runs `cria remote`: the listener a coordinator on the LAN drives this
// host through, in the foreground until it is signalled (docs/specs/REMOTE.md).
// What it answers is internal/remote's; what is here is what has to be true
// before it listens — a port in the tree, nothing on it, and a token.
func (a *app) remote(args []string, version string) int {
	switch {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "token":
		return a.remoteToken()
	case len(args) == 1 && args[0] == "launchd":
		return a.remoteLaunchd()
	case len(args) == 1 && args[0] == "systemd":
		return a.remoteSystemd()
	default:
		return a.usage("remote: cannot route %q; usage: %s", strings.Join(args, " "), remoteSynopsis)
	}

	tree, err := a.tree()
	if err != nil {
		return a.fail("remote: %v", err)
	}
	settingsPath := filepath.Join(tree.Root, configFile)
	port := tree.Settings.Remote.Port
	if port == 0 {
		return a.fail("remote: there is no port to listen on; set `port` under `[remote]` in %s (`cria docs` lists the key)", settingsPath)
	}
	manager, err := a.servers()
	if err != nil {
		return a.fail("remote: %v", err)
	}
	// Asked before the port is bound, because binding does not always notice: a
	// socket on every address binds happily over another process's on loopback
	// alone, and the two would then split the port between them.
	if held, err := remotePortHeld(manager, port, settingsPath); err != nil {
		return a.fail("remote: %v", err)
	} else if held != "" {
		return a.fail("remote: %s", held)
	}
	token, err := a.hostToken()
	if err != nil {
		return a.fail("remote: %v", err)
	}

	// The line a start writes begins before the bind when there is a new token to
	// tell of: a bind that fails has generated one all the same.
	if token.Created {
		a.printf("generated this host's token in %s (`cria remote token` prints it); ", token.Path)
	}

	// A tree may spell an IPv6 address in brackets, which JoinHostPort adds.
	address := net.JoinHostPort(strings.Trim(tree.Settings.RemoteHost(), "[]"), strconv.Itoa(port))
	socket, err := net.Listen("tcp", address)
	if err != nil {
		if token.Created {
			a.printf("not listening\n")
		}
		if held, asked := remotePortHeld(manager, port, settingsPath); asked == nil && held != "" {
			return a.fail("remote: %s", held)
		}
		return a.fail("remote: cannot listen on %s: %v", address, err)
	}

	// Watched before the line that says it listens: whoever reads that line may
	// signal at once.
	ctx, stop := a.signalled()
	defer stop()
	a.printf("listening on %s, cria %s\n", socket.Addr(), version)

	err = remote.Serve(ctx, socket, remote.Handler(remote.Host{
		Version:     version,
		MemoryBytes: a.memoryBytes(),
		Token:       token.Text,
		Servers:     manager,
		Tree:        a.tree,
		Picks:       a.picksStore,
		Cache:       a.hubCache,
		Tools:       a.tools,
		Out:         a.out,
	}))
	if err != nil {
		return a.fail("remote: %v", err)
	}
	return exitOK
}

// remoteToken runs `cria remote token`: print the host's token, generating it
// when there is none. It is how the user carries it to the coordinator, so
// stdout is the token and nothing else.
func (a *app) remoteToken() int {
	token, err := a.hostToken()
	if err != nil {
		return a.fail("remote token: %v", err)
	}
	a.printf("%s\n", token.Text)
	return exitOK
}

func (a *app) hostToken() (remote.Token, error) {
	root, err := a.stateRoot()
	if err != nil {
		return remote.Token{}, err
	}
	return remote.ReadToken(root)
}

// hubCache is one walk of this host's hub cache.
func (a *app) hubCache() (*hubcache.Cache, error) {
	root, err := a.cacheRoot()
	if err != nil {
		return nil, err
	}
	return a.readCache(root)
}

// memoryBytes is this machine's memory, 0 where cria cannot read it
// (docs/specs/REMOTE.md).
func (a *app) memoryBytes() int64 {
	memory, err := a.memory()
	if err != nil {
		return 0
	}
	return memory
}

// remotePortHeld is what a refusal says about whoever holds the listener's port,
// and empty when nothing does. A process is described and not judged: another
// `cria remote` is as likely as a stranger.
func remotePortHeld(manager servers, port int, settingsPath string) (string, error) {
	use, err := manager.PortUse(port)
	if err != nil {
		return "", err
	}
	free := fmt.Sprintf("give the listener a port of its own: `port` under `[remote]` in %s", settingsPath)
	switch {
	case use.Managed != nil:
		return fmt.Sprintf("port %d is already serving %s (pid %d); %s", port, use.Managed.EntryID, use.Managed.PID, free), nil
	case use.Router != nil:
		return fmt.Sprintf("%s, or %s", serve.RouterHolds(port, use.Router.Record), free), nil
	case len(use.Holders) > 0:
		return fmt.Sprintf("port %d is already held:%s\nstop that process, or %s", port, holderLines(use.Holders), free), nil
	}
	return "", nil
}

// watchSignals is a context that ends when the process is asked to stop. A
// second signal is not caught: whoever sends it wants the process gone.
func watchSignals() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}
