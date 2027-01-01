# Native installation on Debian 13

Open Search Bridge runs as a single Go executable under systemd. The example deployment uses a dedicated unprivileged user, local SQLite storage and separate configuration files. It does not require Docker, a database server or a Go runtime in the target environment. The example is intended for Debian 13, including an unprivileged systemd-based LXC container; the target deployment has not been live-tested, so verify it before exposing the service.

## Installation layout

| Path | Purpose |
| --- | --- |
| `/opt/open-search-bridge/bin/open-search-bridge` | Executable, owned by root. |
| `/usr/local/bin/open-search-bridge` | Symbolic link to the installed executable. |
| `/opt/open-search-bridge/config/config.default.toml` | Unmodified defaults from the installed version. |
| `/opt/open-search-bridge/config/config.toml` | Local overrides, preserved on updates. |
| `/opt/open-search-bridge/config/secrets.toml` | Bridge and provider credentials, preserved on updates. |
| `/opt/open-search-bridge/data/` | Persistent SQLite database and sidecar files. |
| `/opt/open-search-bridge/deploy/systemd/open-search-bridge.service` | Installed copy of the supplied service unit. |
| `/etc/systemd/system/open-search-bridge.service` | Active systemd unit, copied from the application directory. |

Application files, configuration and persistent state are kept within `/opt/open-search-bridge`. The installation directory and executable are root-owned. Configuration files are root-owned and readable by the dedicated service group, but not writable by the service. Only the private data directory is owned and writable by the service user. The symbolic link provides convenient command-line access; systemd uses the executable's absolute path directly.

## 1. Build the executable

Use the Go version specified in [go.mod](../go.mod). Follow the [official Go installation instructions](https://go.dev/doc/install) if the required toolchain is not already available. Build on a trusted Linux build machine for the target architecture. The build toolchain is not needed on the target if the executable has already been compiled.

Select the intended Git commit or release tag and build from a clean checkout. Keep the executable, unmodified default configuration and service unit from the same version. The binary embeds the exact bytes of `config.default.toml` at build time; a changed file at build time would become its reference, so verify that the tracked checkout has no local changes before compiling. Git is not required on the deployment target.

~~~sh
git clone https://github.com/ragnarlotus/open-search-bridge.git
cd open-search-bridge
# Check out the selected release tag or commit before building.
# The following status command must produce no output before building.
git status --short --untracked-files=no
go version
mkdir -p bin
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go build -o bin/open-search-bridge ./cmd/open-search-bridge
~~~

Transfer the built executable and the matching configuration and deployment files to the target if building elsewhere.

## 2. Install files and create the service account

The remaining installation commands require root. Run them on the target Debian 13 system from the corresponding repository checkout (or a directory containing the matching files). Install the system CA certificates for HTTPS access to providers and curl for the verification commands if needed.

~~~sh
apt update
apt install ca-certificates curl
~~~

On a new installation, create the dedicated user and group. If an account of this name already exists, first verify that it is the intended dedicated service identity.

~~~sh
adduser --system --group --no-create-home --home /nonexistent \
  --shell /usr/sbin/nologin open-search-bridge

install -d -o root -g root -m 0755 \
  /opt/open-search-bridge \
  /opt/open-search-bridge/bin \
  /opt/open-search-bridge/deploy/systemd
install -d -o root -g open-search-bridge -m 0750 /opt/open-search-bridge/config
install -d -o open-search-bridge -g open-search-bridge -m 0700 /opt/open-search-bridge/data

install -o root -g root -m 0755 bin/open-search-bridge \
  /opt/open-search-bridge/bin/open-search-bridge
ln -sT /opt/open-search-bridge/bin/open-search-bridge \
  /usr/local/bin/open-search-bridge

install -o root -g root -m 0644 deploy/systemd/open-search-bridge.service \
  /opt/open-search-bridge/deploy/systemd/open-search-bridge.service

install -o root -g open-search-bridge -m 0640 config.default.toml \
  /opt/open-search-bridge/config/config.default.toml

if [ ! -e /opt/open-search-bridge/config/config.toml ]; then
  install -o root -g open-search-bridge -m 0640 /dev/null \
    /opt/open-search-bridge/config/config.toml
fi

if [ ! -e /opt/open-search-bridge/config/secrets.toml ]; then
  install -o root -g open-search-bridge -m 0640 secrets.example.toml \
    /opt/open-search-bridge/config/secrets.toml
fi
~~~

The symbolic link is created on a new installation only. If the link path already exists, verify that it points to the intended executable before continuing; do not overwrite an unrelated file. The two conditional installation blocks deliberately preserve existing local configuration files. Check their ownership and permissions before starting the service; they should be `root:open-search-bridge` with mode `0640`. Do not put credentials in the unit file, command line or source checkout.

## 3. Configure the service

Edit `/opt/open-search-bridge/config/config.toml` and set the database path to the persistent state directory. This override is required for the proposed layout: the shipped relative database path would otherwise resolve to the root-owned configuration directory.

~~~toml
[database]
path = "/opt/open-search-bridge/data/open-search-bridge.db"
~~~

The shipped default bind address is `127.0.0.1:8080`. Keep it for the initial local test. In `/opt/open-search-bridge/config/secrets.toml`, set a strong, randomly generated bridge API key, leaving the provider credentials blank for the moment:

~~~toml
[server]
api_key = "REPLACE_WITH_RANDOM_BRIDGE_KEY"

[providers.tavily]
api_key = ""

[providers.firecrawl]
api_key = ""
~~~

Replace the placeholder before starting the service. Both providers remain disabled by default; this permits testing the endpoint without making any provider requests. Never edit the installed `config.default.toml`. The service refuses to start if the file is absent, unreadable, a symbolic link or differs byte for byte from the version embedded in the executable. This includes changes to comments or whitespace. If startup reports an integrity error, review the local changes, move intended overrides to `config.toml` and restore the shipped default file from the exact version used to build the executable. The service does not overwrite or repair any file automatically.

## 4. Install and start the systemd unit

Copy the installed [service unit](../deploy/systemd/open-search-bridge.service) into systemd's system unit directory. Keep the application-local copy for future maintenance.

~~~sh
install -o root -g root -m 0644 /opt/open-search-bridge/deploy/systemd/open-search-bridge.service \
  /etc/systemd/system/open-search-bridge.service

systemd-analyze verify /etc/systemd/system/open-search-bridge.service
systemctl daemon-reload
systemctl enable --now open-search-bridge.service
systemctl status --no-pager open-search-bridge.service
journalctl -u open-search-bridge.service -n 50 --no-pager
~~~

The unit runs the foreground executable as `open-search-bridge` with `/opt/open-search-bridge` as its working directory and `/opt/open-search-bridge/config` as its configuration directory. The private data directory is created during installation, not by systemd. The unit prevents privilege escalation with `NoNewPrivileges`, sets a restrictive `UMask`, and restarts failed processes. The 45-second systemd stop timeout leaves time for the application's 30-second graceful shutdown. Logs are available in the journal. Startup is not an explicit readiness notification; use the HTTP checks below to confirm that the listener is available.

The example deliberately avoids additional filesystem sandbox and namespace settings that may depend on the LXC configuration. The unit does not request additional container privileges. If startup fails, inspect the journal and confirm the account, permissions, executable and configuration paths before changing any service or container security settings.

## 5. Verify the local HTTP endpoint without using provider credits

An unauthenticated request must return HTTP 401:

~~~sh
curl --noproxy '*' --silent --show-error --include --max-time 10 \
  --request POST http://127.0.0.1:8080/search \
  --header 'Content-Type: application/json' \
  --data '{"query":"Open Search Bridge","count":1}'
~~~

For an authenticated check, the following Bash commands read the key without echoing it and pass the authorization header via standard input, not as a command-line argument. Do not enable shell tracing while entering credentials.

~~~bash
read -r -s -p 'Bridge API key: ' bridge_key
printf '\n'
printf 'Authorization: Bearer %s\n' "$bridge_key" | \
  curl --noproxy '*' --silent --show-error --include --max-time 90 \
    --request POST http://127.0.0.1:8080/search \
    --header @- \
    --header 'Content-Type: application/json' \
    --data '{"query":"Open Search Bridge","count":1}'
unset bridge_key
~~~

With both providers disabled, the expected response is HTTP 503 with `{"error":"no-provider-available"}`. This confirms that authentication and search coordination are reachable without consuming credits.

## 6. Enable providers and connect Open WebUI

Set the provider keys in `secrets.toml`. Tavily requires a valid key; Firecrawl can use either a key or its documented keyless mode. Add the enabled providers and the desired monthly request limits to `config.toml`, retaining the database override from step 3. For example:

~~~toml
[database]
path = "/opt/open-search-bridge/data/open-search-bridge.db"

[providers.tavily]
enabled = true
monthly_limit = 100

[providers.firecrawl]
enabled = true
monthly_limit = 50
~~~

These are example limits, not values retrieved from provider accounts. The default entries use the shipped adapter types. To add other instances of an existing adapter with independent credentials and budgets, see the [multiple-instance configuration example](../README.md#multiple-instances-of-the-same-adapter). One local quota reservation is one admitted attempt; standard Tavily basic searches cost one credit, and Firecrawl Instant searches in the adapter's results band cost two credits. Choose limits according to available credits, other usage and the applicable reset day.

If Open WebUI is running on another machine or container, set `server.host` to an address reachable from Open WebUI, for example:

~~~toml
[server]
host = "0.0.0.0"
port = 8080
~~~

Binding to all interfaces is only an example. Prefer a specific private interface where practical and restrict access with network firewall rules. The bridge serves plain HTTP; use TLS termination for traffic crossing an untrusted network. Do not expose the HTTP listener directly to the public Internet.

Restart the service after any configuration or credential change.

~~~sh
systemctl restart open-search-bridge.service
systemctl status --no-pager open-search-bridge.service
~~~

Repeat the authenticated curl check from step 5 (adjust the address if necessary). **This is now a live search and may consume provider credits**, including additional attempts if failover occurs. A successful response is an array of search results (possibly empty).

In Open WebUI v0.14.3's administrator Web Search settings:

| Setting | Value |
| --- | --- |
| Enable Web Search | Enabled |
| Web Search Engine | External |
| External Web Search URL | `http://bridge.example.invalid:8080/search` |
| External Web Search API Key | The bridge API key from `[server]` in secrets.toml |

Replace the example hostname and port with the actual address reachable from Open WebUI. If using a TLS reverse proxy, use its HTTPS URL including the actual external port and the `/search` path. The equivalent configuration fields in v0.14.3 are `ENABLE_WEB_SEARCH`, `WEB_SEARCH_ENGINE=external`, `EXTERNAL_WEB_SEARCH_URL` and `EXTERNAL_WEB_SEARCH_API_KEY`; existing persisted settings should be reviewed in the administrator UI. Provider API keys remain solely in the bridge.

## 7. Maintain and upgrade

The core applies versioned SQLite migrations on startup. A newer schema is not automatically downgraded. Before an update, stop the service and make a protected backup of the complete SQLite state directory and configuration, including credentials:

~~~sh
systemctl stop open-search-bridge.service
backup_dir=$(mktemp -d /root/open-search-bridge-backup.XXXXXXXX)
cp -a /opt/open-search-bridge/config "$backup_dir/config"
cp -a /opt/open-search-bridge/data "$backup_dir/state"
~~~

Keep this backup private and preserve ownership and permissions. Do not copy only a running SQLite database file: WAL files may contain committed state. Verify the backup before proceeding.

Build or obtain the new executable, retain a copy of the previous version, and install the new binary, shipped default configuration and application-local service unit from the same checkout using the corresponding file installation commands in step 2. Copy the updated unit into `/etc/systemd/system/` as in step 4. There is no need to recreate the service account, directories or executable symbolic link. Keep `config.toml`, `secrets.toml` and the data directory unchanged unless a documented configuration change requires an edit. Do not remove and replace the entire application directory during an update. Review new defaults and any migration notes, then reload the service unit if changed and start the service.

~~~sh
systemd-analyze verify /etc/systemd/system/open-search-bridge.service
systemctl daemon-reload
systemctl start open-search-bridge.service
systemctl status --no-pager open-search-bridge.service
journalctl -u open-search-bridge.service -n 50 --no-pager
~~~

If a rollback requires an earlier SQLite schema, restore the compatible complete state directory from the protected pre-update backup while the service is stopped. Do not overwrite or mix database files and WAL sidecars in place. Restore the matching executable and defaults as well; restoring a backup may discard requests recorded after it was taken.

## References

- [Debian 13 systemd.service(5)](https://manpages.debian.org/trixie/systemd/systemd.service.5.en.html)
- [Debian 13 systemd.exec(5)](https://manpages.debian.org/trixie/systemd/systemd.exec.5.en.html)
- [Debian 13 adduser(8)](https://manpages.debian.org/trixie/adduser/adduser.8.en.html)
- [SQLite write-ahead logging](https://www2.sqlite.org/wal.html)
- [Open WebUI v0.14.3 configuration source](https://github.com/open-webui/open-webui/blob/v0.14.3/backend/open_webui/config.py)
