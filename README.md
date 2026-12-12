# IRC over SSH

Self-hosted IRC server and terminal client in Go with SSH tunnel support.

## Build

Requires Go 1.22+.

```bash
make build
```

Binaries are written to `bin/ircd`, `bin/irc`, and `bin/irc-ssh`.

## Usage

Start the server on loopback:

```bash
./bin/ircd -addr 127.0.0.1:6667
```

Connect directly:

```bash
./bin/irc -server 127.0.0.1:6667 -nick alice -channels "#general"
```

Connect through an SSH tunnel:

```bash
./bin/irc -ssh chat.example.com:22 -ssh-user alice -server 127.0.0.1:6667 -nick alice -channels "#general"
```

Local SSH port-forwarding only:

```bash
./bin/irc -ssh chat.example.com:22 -ssh-user alice -server 127.0.0.1:6667 -forward-only 127.0.0.1:6667
```

Or via OpenSSH:

```bash
ssh -N -L 6667:127.0.0.1:6667 alice@chat.example.com
./bin/irc -server 127.0.0.1:6667 -nick alice
```

SSH-native gateway (connect directly with `ssh`):

```bash
./bin/irc-ssh -addr 0.0.0.0:2222 -irc-addr 127.0.0.1:6667 -authorized-keys ~/.ssh/authorized_keys
ssh -p 2222 alice@chat.example.com
```

## Authentication

Shared server password:

```bash
IRCD_PASSWORD="change-me" ./bin/ircd -addr 127.0.0.1:6667
IRC_PASSWORD="change-me" ./bin/irc -server 127.0.0.1:6667 -nick alice
```

Per-user bcrypt credentials (`username:bcrypt_hash`):

```bash
./bin/ircd -hash-password
./bin/ircd -addr 127.0.0.1:6667 -users-file /etc/irc-over-ssh/users.txt
```

## Deployment

Install `ircd` and `irc-ssh`, then enable [`deploy/ircd.service`](deploy/ircd.service) and optionally [`deploy/irc-ssh.service`](deploy/irc-ssh.service):

```bash
sudo install -m 0755 bin/ircd /usr/local/bin/ircd
sudo install -m 0755 bin/irc-ssh /usr/local/bin/irc-ssh
sudo cp deploy/ircd.service deploy/irc-ssh.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now ircd
```
