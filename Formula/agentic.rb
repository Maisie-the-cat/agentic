# Homebrew formula for the agentic inventory server.
#
# Status: UNVERIFIED on macOS (no Mac/Homebrew was available when this was
# written; Ruby was not available in the build environment either, so this
# file has only been reviewed by eye). Treat the first real install as a
# test and fix whatever breaks.
#
# This is currently a HEAD-only formula: there is no tagged release yet, so
# there is deliberately no `url`/`sha256` stanza. (An earlier draft carried
# a placeholder v0.1.0 URL with an all-zero sha256; that could only fail
# with a confusing checksum/download error, so it was removed.) When a
# release is tagged, add e.g.
#   url "https://github.com/Maisie-the-cat/agentic/archive/refs/tags/v0.1.0.tar.gz"
#   sha256 "<real SHA-256 of that archive>"
# and drop the --HEAD requirement below. Never ship a placeholder sha256.
#
# Install (the repository is private and is NOT named homebrew-*, so the
# one-argument `brew tap Maisie-the-cat/agentic` form cannot work — it
# would look for github.com/Maisie-the-cat/homebrew-agentic. The
# two-argument form takes an explicit clone URL/path and has no naming
# requirement; Formula/ at the repo root is a recognised tap layout):
#
#   # From a local clone (tap itself needs no GitHub auth):
#   brew tap Maisie-the-cat/agentic "$(pwd)"
#   brew install --HEAD Maisie-the-cat/agentic/agentic
#
#   # Or straight from GitHub (needs git credentials for the private repo;
#   # an SSH URL works if your key is on the account):
#   brew tap Maisie-the-cat/agentic git@github.com:Maisie-the-cat/agentic.git
#   brew install --HEAD Maisie-the-cat/agentic/agentic
#
# Note: `brew install ./Formula/agentic.rb` is NOT documented here because
# current Homebrew loads formulae from taps, not arbitrary file paths.
# Also note the `head` URL below is cloned by Homebrew at install time, so
# even a local tap still needs GitHub access to the private repo unless
# that URL is changed. All of this is unverified until run on a Mac.
class Agentic < Formula
  desc "Self-hosted personal inventory server (books, DVDs, games, music)"
  homepage "https://github.com/Maisie-the-cat/agentic"
  license "GPL-3.0-only"
  head "https://github.com/Maisie-the-cat/agentic.git", branch: "main"

  # server/go.mod requires Go 1.23.0; Homebrew's go formula tracks a much
  # newer release, which satisfies that. There is no supported way to pin
  # a minimum Go version in a formula dependency.
  depends_on "go" => :build

  def install
    cd "server" do
      # std_go_args supplies -trimpath and -o bin/agentic; passing ldflags
      # replaces its default "-s -w", so repeat them. For a HEAD build
      # #{version} is the HEAD revision string, not a release number.
      system "go", "build", *std_go_args(ldflags: "-s -w -X main.Version=#{version}"),
             "./cmd/agentic"
    end
  end

  service do
    # Loopback only, matching the server's own default. LAN access is a
    # deliberate opt-in (see caveats); do not change this to 0.0.0.0 here.
    run [opt_bin/"agentic", "serve", "--addr", "127.0.0.1:8471"]
    keep_alive true
    log_path var/"log/agentic.log"
    error_log_path var/"log/agentic.log"
  end

  def caveats
    <<~EOS
      Data is stored in:
        ~/Library/Application Support/agentic
      (override with --data-dir).

      IMPORTANT: generate your API token BEFORE starting the service:
        agentic token
      Otherwise the server generates one on first start and prints it to
      its log (#{var}/log/agentic.log under `brew services`), where it
      would sit in plain text. `agentic token` rotates it at any time;
      only its SHA-256 hash is stored.

      The service binds 127.0.0.1:8471 only. To reach it from the Android
      app on your LAN, stop the service and run it manually with:
        agentic serve --addr 0.0.0.0:8471
      Only do this on a network you trust: traffic is plain HTTP and the
      API token is the only authentication. Never expose it directly to
      the internet; use Tailscale/WireGuard or a TLS reverse proxy.

      Run as a background service with:
        brew services start agentic
    EOS
  end

  test do
    assert_match "agentic", shell_output("#{bin}/agentic version")
  end
end
