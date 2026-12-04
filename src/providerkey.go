package src

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/codeliter/codeforge/src/modelcatalog"
)

var (
	errProviderKeyUsage = errors.New("usage: codeforge provider key PROVIDER")
	errUnknownProvider  = errors.New("not a provider Empryo knows")
)

// keyNotGivenError says where the key is expected. The agent reads it and asks for the key with request_secret, which
// puts it in that variable without it ever passing through the chat.
type keyNotGivenError struct{ provider, env string }

func (e keyNotGivenError) Error() string {
	return fmt.Sprintf("no %s key in $%s; ask for it with request_secret (name %s), then run codeforge provider key %s again",
		e.provider, e.env, e.env, e.provider)
}

// runProviderKey saves a provider's API key in Empryo. The key comes from the provider's own variable, where
// request_secret puts it, or, at a terminal, from a hidden prompt; it is never an argument, so it stays out of the
// chat and the shell history.
func runProviderKey(ctx context.Context, home, bin string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errProviderKeyUsage
	}
	name := args[0]
	list := listProviders(ctx, bin)
	i := slices.IndexFunc(list, func(p providerStatus) bool { return p.name == name })
	if i < 0 || list[i].env == "" {
		return fmt.Errorf("%s: %w; codeforge provider lists them", name, errUnknownProvider)
	}
	key := os.Getenv(list[i].env)
	if key == "" {
		if !interactive() {
			return keyNotGivenError{name, list[i].env}
		}
		fmt.Fprintf(out, "Paste the %s API key (hidden), then Enter: ", name)
		b, err := readSecret()
		fmt.Fprintln(out)
		if err != nil {
			return err
		}
		key = string(b)
	}
	if err := setProviderKey(ctx, out, bin, name, key); err != nil {
		return err
	}
	// A new key changes which models there are, so the saved list is rebuilt on the next launch.
	modelcatalog.ClearCache(home)
	fmt.Fprintf(out, "Saved the %s key in Empryo; its models are available from the next run.\n", name)
	return nil
}
