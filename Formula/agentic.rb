# Homebrew formula for the agentic inventory server.
#
# Status: UNVERIFIED on a real Mac. The CI macOS job
# (.github/workflows/ci.yml) taps the checkout, installs --HEAD, runs
# `brew test` and smoke-tests `brew services`, and has run green, but
# macOS runners are also frequently cancelled before assignment for
# this account. Treat the first real install as a test.
#
# Stable stanza: v0.1.0, with the real SHA-256 of the GitHub tag
# archive (verified by downloading it; never ship a placeholder).
# WARNING: v0.1.0 predates household users, delta sync, automatic
# backups and much else on main -- stable is the old release, HEAD
# is current. Until a new tag is cut from current main, --HEAD is
# the recommended install (below); bump url/sha256 together at the
# next release.
#
# Install (the repository is public but is NOT named homebrew-*, so the
# one-argument `brew tap Maisie-the-cat/agentic` form cannot work — it
# would look for github.com/Maisie-the-cat/homebrew-agentic. The
# two-argument form takes an explicit clone URL and has no naming
# requirement; Formula/ at the repo root is a recognised tap layout.
# No GitHub account or credentials are needed):
#
#   brew tap Maisie-the-cat/agentic https://github.com/Maisie-the-cat/agentic.git
#   brew install --HEAD Maisie-the-cat/agentic/agentic   # current main
#   brew install Maisie-the-cat/agentic/agentic          # stable v0.1.0 (old)
#
# Note: `brew install ./Formula/agentic.rb` is NOT documented here because
# current Homebrew loads formulae from taps, not arbitrary file paths.
# All of this is unverified until run on a Mac.
class Agentic < Formula
  desc "Self-hosted personal inventory server (books, DVDs, games, music)"
  homepage "https://github.com/Maisie-the-cat/agentic"
  # Implemented licence metadata is GPL-3.0-only; whether the
  # project is GPL-3.0-only or GPL-3.0-or-later is Samuel's open
  # decision (see README "Licence") -- this stanza records the
  # implemented metadata, it does not settle the question.
  license "GPL-3.0-only"
  url "https://github.com/Maisie-the-cat/agentic/archive/refs/tags/v0.1.0.tar.gz"
  sha256 "487e03c4a5d16b68f7c0cf6b1073ebdb5969e0f21a0d2957bdb710c7fbb7c1de"
  head "https://github.com/Maisie-the-cat/agentic.git", branch: "main"

  livecheck do
    url :stable
    strategy :github_latest
  end

  # server/go.mod requires Go 1.26.12 (keep this comment in step with
  # it; CI reads the version from go.mod, this formula cannot).
  # Homebrew's go formula tracks a current release, which should
  # satisfy that, but there is no supported way to pin a minimum Go
  # version in a formula dependency — so `install` checks below and
  # fails with a clear message instead of a toolchain error.
  depends_on "go" => :build

  def install
    # `go version` may report go1.26 without a patch component.
    go_version = Utils.safe_popen_read("go", "version")[/go(\d+\.\d+(?:\.\d+)?)/, 1]
    if go_version && Version.new(go_version) < Version.new("1.26.12")
      odie "agentic requires Go >= 1.26.12 (server/go.mod); found #{go_version}. " \
           "Upgrade Homebrew's go formula: brew upgrade go"
    end
    cd "server" do
      # std_go_args supplies -trimpath and -o bin/agentic; passing ldflags
      # replaces its default "-s -w", so repeat them. For a HEAD build
      # #{version} is the HEAD revision string, not a release number.
      system "go", "build", *std_go_args(ldflags: "-s -w -X main.Version=#{version}"),
             "./cmd/agentic"
    end
    # Licence notice travels with the installed package.
    doc.install "LICENSE", "README.md"
  end

  service do
    # Bind address is configurable via AGENTIC_ADDR (the server reads it
    # as the default that --addr would override; no --addr is passed
    # here precisely so the environment wins). Loopback only by
    # default, matching the server's own default; LAN access is a
    # deliberate opt-in (see caveats for how to change it).
    run [opt_bin/"agentic", "serve"]
    environment_variables AGENTIC_ADDR: "127.0.0.1:8471"
    # Restart only after a crash/non-zero exit, not after a clean stop,
    # and at most once a minute: a server that fails immediately (bad
    # data dir, port taken) must not spin in a tight restart loop
    # filling the log. launchd's own default throttle is 10 seconds.
    keep_alive successful_exit: false
    throttle_interval 60
    # stdout and stderr in separate files. Neither launchd nor
    # Homebrew rotates these; see caveats for bounding them.
    log_path var/"log/agentic.log"
    error_log_path var/"log/agentic-error.log"
  end

  def caveats
    <<~EOS
      VERSION WARNING: the stable stanza is v0.1.0, which predates
      household users, delta sync, automatic backups and much else
      on main. If you installed without --HEAD you have that old
      release; the current code is:
        brew install --HEAD Maisie-the-cat/agentic/agentic
      Stable will move when a new release tag is cut from main.

      Data is stored in:
        ~/Library/Application Support/agentic
      (override with --data-dir).

      IMPORTANT: generate your API token BEFORE starting the service:
        agentic token
      Otherwise the server generates one on first start and prints it to
      its error log (#{var}/log/agentic-error.log under `brew services`),
      where it would sit in plain text. `agentic token` rotates it at
      any time; only its SHA-256 hash is stored.

      The service binds 127.0.0.1:8471 only (AGENTIC_ADDR in the
      service definition). To reach it from the Android app on your
      LAN, either run it manually instead:
        agentic serve --addr 0.0.0.0:8471
      or edit AGENTIC_ADDR to 0.0.0.0:8471 in the generated launchd
      plist (~/Library/LaunchAgents/homebrew.mxcl.agentic.plist) and
      `brew services restart agentic`. Note the plist is regenerated
      when the formula is reinstalled/upgraded, so reapply the edit
      then. Only do this on a network you trust: traffic is plain HTTP
      and the API token is the only authentication. Never expose it
      directly to the internet; use Tailscale/WireGuard or a TLS
      reverse proxy.

      Logs: #{var}/log/agentic.log (stdout) and
      #{var}/log/agentic-error.log (stderr). launchd does not rotate
      them, so they grow without bound (one line per request). Bound
      them with newsyslog (see `man newsyslog` for the config format;
      a user config can live in ~/Library/Logs/newsyslog.conf and be
      run from cron/launchd), or truncate them while the service is
      stopped. The service restarts at most once a minute after a
      crash, so a failing server cannot fill the log in a tight loop.

      Run as a background service with:
        brew services start agentic
    EOS
  end

  test do
    assert_match "agentic", shell_output("#{bin}/agentic version")
  end
end
