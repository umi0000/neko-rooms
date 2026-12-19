# neko-rooms

<p align="center">
  <img src="https://img.shields.io/github/v/release/m1k1o/neko-rooms" alt="release">
  <img src="https://img.shields.io/github/license/m1k1o/neko-rooms" alt="license">
  <img src="https://img.shields.io/docker/pulls/m1k1o/neko-rooms" alt="pulls">
  <img src="https://img.shields.io/github/issues/m1k1o/neko-rooms" alt="issues">
  <a href="https://discord.gg/3U6hWpC" ><img src="https://discordapp.com/api/guilds/665851821906067466/widget.png" alt="Chat on discord"></a>
</p>

Simple room management system for [n.eko](https://github.com/m1k1o/neko). Self hosted rabb.it alternative.

<div align="center">
  <img src="https://github.com/m1k1o/neko-rooms/raw/master/docs/rooms.png" alt="rooms">
  <img src="https://github.com/m1k1o/neko-rooms/raw/master/docs/new_room.png" alt="new room">
  <img src="https://github.com/m1k1o/neko-rooms/raw/master/docs/neko.gif" alt="n.eko">
</div>

## Zero-knowledge installation (with HTTPS)

No experience with Docker and reverse proxy? No problem! Follow these steps to set up your Neko Rooms quickly and securely:

- Rent a VPS with public IP and OS Ubuntu.
- Get a domain name pointing to your IP (you can even get some for free).
- Run install script and follow instructions.
- Secure using HTTPs thanks to Let's Encrypt and Traefik or NGINX.

```bash
wget -O neko-rooms-traefik.sh https://raw.githubusercontent.com/m1k1o/neko-rooms/master/traefik/install
sudo bash neko-rooms-traefik.sh
```

### Community Installation Scripts

We have community-contributed installation scripts available. Check out our [community installation guides](./community/README.md) for instructions on installing neko-rooms on various Linux distributions. These scripts are maintained by the community and support different Linux distributions like Arch Linux, Fedora, and more.

## How to start

If you want to use Traefik as reverse proxy, visit [installation guide for traefik as reverse proxy](./traefik/).

Otherwise modify variables in `docker-compose.yml` and just run `docker-compose up -d`.

### Download images / update

You need to pull all your images, that you want to use with neko-room. Otherwise, you might get this error: `Error response from daemon: No such image:` (see issue #1).

```sh
docker pull ghcr.io/m1k1o/neko/firefox
docker pull ghcr.io/m1k1o/neko/chromium
# etc...
```

If you want to update neko image, you need to pull new image and recreate all rooms, that use old image. To update neko rooms, simply run:

```sh
docker-compose pull
docker-compose up -d
```

### Keycloak for Chromium rooms (optional)

The management page and `/api` still use the administrator username and password.
For Keycloak access, use the built-in room proxy (`/room/`), enable storage, and
build the trusted drag-and-drop Chromium image as `neko-new/chromium:drag-drop`.
An older image with the same tag will not work. Keep room HTTP ports private.
Serve the application over HTTPS, preserving the public Host and WebSocket upgrades.

Create a confidential OpenID Connect client with Standard Flow and PKCE S256.
Register `https://rooms.example.com/auth/callback`, the post-logout redirect
`https://rooms.example.com/user/` and the back-channel logout URL
`https://rooms.example.com/auth/backchannel-logout`. Include `preferred_username`
in the ID token. For group grants, add a Group Membership mapper with full paths
to the `groups` ID token claim in a default client scope. Keep usernames unique
and non-editable; remove grants before reassigning names.

Add these settings to the existing `.env` (replace the example origin and issuer):

```dotenv
NEKO_ROOMS_INSTANCE_URL=https://rooms.example.com/
NEKO_ROOMS_OIDC_ISSUER=https://sso.example.com/realms/neko
NEKO_ROOMS_OIDC_CLIENT_ID=neko-rooms
NEKO_ROOMS_OIDC_CLIENT_SECRET=your-client-secret
```

Use one manager instance per storage directory. Back up `/data/.auth` privately
with the room data: it contains the generated signing key and room permissions.
Do not mount it in a room. Leaving all three OIDC settings empty keeps legacy
password mode. Partial settings or failed issuer discovery prevent startup.

- Administrators: use **Access** to grant access by exact Keycloak username or
  full group path (one per line). Room admins can enter and moderate the room,
  but cannot manage the platform. Empty lists deny all Keycloak users. Use
  **Open** from the management page to enter as the management administrator.
- Users: open `/user/` or a shared `/room/<name>/` URL. Self-service creation
  is disabled by default. **Allow Keycloak users to create rooms** permits
  fresh Chromium rooms only, with the creator initially listed as a room user.
- Existing password rooms are not automatically converted. Stop a legacy
  Chromium room cleanly, then use **Copy room**, choose a new name, select
  **Inherit browser data** if needed, and set the new access lists. Inherited
  profiles may include active website logins. Copying a running trusted profile
  temporarily disconnects the source while it is stopped for the snapshot.

### Enable storage

You might have encountered this error:

> Mounts cannot be specified because storage is disabled or unavailable.

If you didn't specify storage yet, you can do it using [this tutorial](./docs/storage.md).

### Use nvidia GPU

If you want to use nvidia GPU, you need to install [nvidia-docker](https://github.com/NVIDIA/nvidia-docker).

Change neko images to nvidia images in `docker-compose.yml` using envorinment variable `NEKO_ROOMS_NEKO_IMAGES`:

```bash
NEKO_ROOMS_NEKO_IMAGES="
  ghcr.io/m1k1o/neko/nvidia-chromium:latest
  ghcr.io/m1k1o/neko/nvidia-google-chrome:latest
  ghcr.io/m1k1o/neko/nvidia-microsoft-edge:latest
  ghcr.io/m1k1o/neko/nvidia-brave:latest
"
```

When creating new room, you need to specify to use GPU in expext settings.

### Docs

For more information visit [docs](./docs).

### Roadmap:
 - [x] add GUI
 - [x] add HTTPS support
 - [x] add authentication provider for traefik
 - [x] allow specifying custom ENV variables
 - [x] allow mounting directories for persistent data
 - [x] optionally remove Traefik as dependency
 - [ ] add upgrade button
 - [ ] auto pull images, that do not exist
 - [ ] add bearer token to for API
 - [ ] add docker SSH / TCP support
 - [ ] add docker swarm support
 - [ ] add k8s support
