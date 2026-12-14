package search

import (
	"slices"
	"strings"
)

// names are the products, formats and protocols a question can be about. Who
// names one wants that one: "why is my docker image so big" has nothing to do
// with the size of a photo, however many of its words a recipe for photos has.
// A word with another meaning ("go", "word", "bind") is not here.
var names = func() map[string]bool {
	m := make(map[string]bool)
	for _, w := range strings.Fields(`
docker podman kubernetes k8s k3s helm nginx apache caddy traefik haproxy openresty iis tomcat
postgres postgresql mysql mariadb sqlite mongodb redis valkey elasticsearch kafka rabbitmq
proxmox pve pbs vmware esxi virtualbox truenas synology openmediavault zfs btrfs lvm ceph nfs samba smb
wireguard openvpn tailscale ipsec pihole adguard unbound powerdns cloudflare aws s3 azure gcp
terraform ansible jenkins git svn gitlab github gitea prometheus grafana loki zabbix fail2ban crowdsec
ufw iptables nftables firewalld systemd launchd cron certbot ssh sftp ftp smtp imap dhcp vpn vlan rdp vnc
python nodejs npm java javascript typescript php ruby rust golang wordpress django flask fastapi react
vllm ollama pytorch cuda mlx gpg luks usb bluetooth wifi
mac macos osx windows linux debian ubuntu fedora centos alpine android finder safari chrome firefox
excel powerpoint outlook gmail slack telegram whatsapp vim emacs vscode tmux raspberry arduino homebrew ffmpeg
pdf docx xlsx pptx csv json yaml toml xml html epub png jpg jpeg gif svg webp heic mp3 wav flac mp4 mkv mov
zip rar 7z iso pfx p12`) {
		m[w] = true
	}
	return m
}()

// sizes are the words for big things. Who looks for the big files does not want
// to find one by its name.
var sizes = map[string]bool{"large": true, "larger": true, "largest": true, "big": true, "bigger": true, "biggest": true, "huge": true, "heavy": true, "heaviest": true,
	"grande": true, "grandi": true, "grosso": true, "grossi": true, "grosse": true, "pesante": true, "pesanti": true, "enorme": true, "enormi": true}

// systems are the names of the operating system a program can run on.
var systems = map[string][]string{
	"darwin": {"mac", "macos", "osx"},
	"linux":  {"linux", "debian", "ubuntu", "fedora", "centos", "alpine"},
}

// NamesIn returns the names of products, formats and protocols in a text.
func NamesIn(text string) []string {
	return slices.DeleteFunc(Words(text), func(w string) bool { return !names[w] })
}

// IgnoresName reports whether one of the missing words is the name of a product,
// a format or a protocol, or says how big a thing is. The names of goos do not count: a command of this
// machine answers a question about "my mac" without saying it.
func IgnoresName(query string, missing []Missing, goos string) bool {
	for _, w := range Words(query) {
		if (names[w] || sizes[w]) && !slices.Contains(systems[goos], w) &&
			slices.ContainsFunc(missing, func(m Missing) bool { return m.Stem == Stem(w) }) {
			return true
		}
	}
	return false
}
