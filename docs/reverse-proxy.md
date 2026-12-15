# Reverse Proxy Configuration

This guide covers configuring oCMS behind popular reverse proxy servers. Running oCMS behind a reverse proxy enables SSL termination, load balancing, and improved security.

## Prerequisites

Before configuring a reverse proxy:

1. oCMS running on your server (default: `localhost:8080`)
2. Domain name pointing to your server
3. SSL certificate (Let's Encrypt recommended)

## Environment Configuration

When running behind a reverse proxy, configure oCMS:

```bash
# Server binds to localhost only (proxy handles external traffic)
export OCMS_SERVER_HOST=127.0.0.1
export OCMS_SERVER_PORT=8080
export OCMS_ENV=production
# Trust forwarding headers only from the proxy (IPs or CIDRs, comma-separated)
export OCMS_TRUSTED_PROXIES=127.0.0.1
```

oCMS honors the client-address headers `X-Forwarded-For` and `X-Real-IP`, and the `X-Forwarded-Host` and `X-Forwarded-Proto` headers used to resolve a page's public origin, only when the connection comes from an address in `OCMS_TRUSTED_PROXIES`. Without it every visitor appears with the proxy's address, so rate limiting, account lockout, analytics, hCaptcha and GeoIP all see the proxy instead of the client, and Sentinel stops auto-banning if the proxy is on a loopback, private, link-local or CGNAT address. A proxy on a public address (a CDN, a load balancer, nginx on another host) can still be banned, and every visitor with it. When such a non-public peer that is not listed sends `X-Forwarded-For` or `X-Real-IP`, oCMS logs a warning naming it, once per peer and process (at most 64 peers); it usually means the list is unset or names an old proxy address. Check the real forwarding chain before relying on automatic bans. With `OCMS_ENV=production`, startup fails while it is unset unless `OCMS_REQUIRE_TRUSTED_PROXIES=false`. See the [README](../README.md) for the other production requirements, such as `OCMS_API_ALLOWED_CIDRS`.

---

## HTML and CDN caching

Honor the origin's `Cache-Control: no-store` on [public theme HTML](caching.md#public-html),
including error pages. Disable any "cache everything" rule, forced TTL or stale
fallback for HTML. Keep caching enabled for static assets.

If a CDN or proxy previously cached HTML, deploy the new policy to all instances,
then purge cached HTML once at every layer, including language and query variants.
The new header cannot evict copies already stored. Once all layers honor it,
edits, unpublishes and deletions require no further HTML purges. Markdown
responses, feeds, the sitemap and redirects keep their own cache policies, and
each oCMS instance still keeps its own in-memory caches.

To verify the policy, request the same public page twice through the proxy.
Both responses should include `no-store` and have different nonces in
`Content-Security-Policy`.

## Nginx

Nginx is a high-performance web server commonly used as a reverse proxy.

### Basic Configuration

Create `/etc/nginx/sites-available/ocms`:

```nginx
server {
    listen 80;
    server_name example.com www.example.com;

    # Redirect HTTP to HTTPS
    return 301 https://$server_name$request_uri;
}

server {
    listen 443 ssl http2;
    server_name example.com www.example.com;

    # SSL Configuration
    ssl_certificate /etc/letsencrypt/live/example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/example.com/privkey.pem;
    ssl_session_timeout 1d;
    ssl_session_cache shared:SSL:50m;
    ssl_session_tickets off;

    # Modern SSL configuration
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ciphers ECDHE-ECDSA-AES128-GCM-SHA256:ECDHE-RSA-AES128-GCM-SHA256:ECDHE-ECDSA-AES256-GCM-SHA384:ECDHE-RSA-AES256-GCM-SHA384;
    ssl_prefer_server_ciphers off;

    # HSTS (optional, uncomment if you're sure)
    # add_header Strict-Transport-Security "max-age=63072000" always;

    # Client body size for file uploads
    client_max_body_size 100M;

    # Proxy headers (keep them all at this level: a location that sets its own
    # proxy_set_header directives stops inheriting the ones from here)
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";

    # Timeouts
    proxy_connect_timeout 60s;
    proxy_send_timeout 60s;
    proxy_read_timeout 60s;

    # Main application
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
    }

    # Static assets caching
    location /static/ {
        proxy_pass http://127.0.0.1:8080;
        expires 1y;
        add_header Cache-Control "public, immutable";
    }

    # Theme static assets
    location /themes/ {
        proxy_pass http://127.0.0.1:8080;
        expires 1y;
        add_header Cache-Control "public, immutable";
    }

    # Uploads with longer cache
    location /uploads/ {
        proxy_pass http://127.0.0.1:8080;
        expires 30d;
        add_header Cache-Control "public";
    }

    # Health check (no logging)
    location /health {
        proxy_pass http://127.0.0.1:8080;
        access_log off;
    }

    # Deny access to sensitive files
    location ~ /\. {
        deny all;
    }
}
```

### Enable the Site

```bash
# Create symlink
sudo ln -s /etc/nginx/sites-available/ocms /etc/nginx/sites-enabled/

# Test configuration
sudo nginx -t

# Reload Nginx
sudo systemctl reload nginx
```

### With Load Balancing (Multiple Instances)

For high availability with multiple oCMS instances:

```nginx
upstream ocms_backend {
    least_conn;
    server 127.0.0.1:8080 weight=1;
    server 127.0.0.1:8081 weight=1;
    server 127.0.0.1:8082 weight=1 backup;

    keepalive 32;
}

server {
    listen 443 ssl http2;
    server_name example.com;

    # ... SSL configuration same as above ...

    location / {
        proxy_pass http://ocms_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

**Note**: Each instance keeps its own in-memory caches (config, sitemap, pages, menus, languages, translations). Setting `OCMS_REDIS_URL` connects a Redis backend, but these caches are not stored in or shared through it, so a change made on one instance invalidates only that instance's caches (see [Caching](caching.md)).

Content imports (**Admin > Import**) stage the uploaded file on the instance that received it, so route one administrator session to the same instance (for example `ip_hash` or a cookie-based `sticky` directive) or run imports against a single instance.

---

## Apache

Apache HTTP Server with mod_proxy for reverse proxying.

### Enable Required Modules

```bash
sudo a2enmod proxy
sudo a2enmod proxy_http
sudo a2enmod ssl
sudo a2enmod headers
sudo a2enmod rewrite
```

### Basic Configuration

Create `/etc/apache2/sites-available/ocms.conf`:

```apache
<VirtualHost *:80>
    ServerName example.com
    ServerAlias www.example.com

    # Redirect to HTTPS
    RewriteEngine On
    RewriteCond %{HTTPS} off
    RewriteRule ^ https://%{HTTP_HOST}%{REQUEST_URI} [L,R=301]
</VirtualHost>

<VirtualHost *:443>
    ServerName example.com
    ServerAlias www.example.com

    # SSL Configuration
    SSLEngine on
    SSLCertificateFile /etc/letsencrypt/live/example.com/fullchain.pem
    SSLCertificateKeyFile /etc/letsencrypt/live/example.com/privkey.pem

    # Modern SSL settings
    SSLProtocol all -SSLv3 -TLSv1 -TLSv1.1
    SSLCipherSuite ECDHE-ECDSA-AES128-GCM-SHA256:ECDHE-RSA-AES128-GCM-SHA256:ECDHE-ECDSA-AES256-GCM-SHA384:ECDHE-RSA-AES256-GCM-SHA384
    SSLHonorCipherOrder off
    SSLSessionTickets off

    # Proxy settings
    ProxyPreserveHost On
    ProxyRequests Off

    # Pass real IP to backend
    RequestHeader set X-Real-IP "%{REMOTE_ADDR}s"
    RequestHeader set X-Forwarded-Proto "https"

    # Main application proxy
    ProxyPass / http://127.0.0.1:8080/
    ProxyPassReverse / http://127.0.0.1:8080/

    # Timeouts
    ProxyTimeout 60

    # Static asset caching
    <LocationMatch "^/(static|themes)/">
        Header set Cache-Control "public, max-age=31536000, immutable"
    </LocationMatch>

    <Location /uploads/>
        Header set Cache-Control "public, max-age=2592000"
    </Location>

    # Health check (no logging)
    <Location /health>
        SetEnv nolog
    </Location>

    # Logging
    ErrorLog ${APACHE_LOG_DIR}/ocms_error.log
    CustomLog ${APACHE_LOG_DIR}/ocms_access.log combined env=!nolog
</VirtualHost>
```

### Enable the Site

```bash
# Enable site
sudo a2ensite ocms.conf

# Disable default site (optional)
sudo a2dissite 000-default.conf

# Test configuration
sudo apache2ctl configtest

# Restart Apache
sudo systemctl restart apache2
```

### With Load Balancing

For multiple backend servers:

```apache
<Proxy "balancer://ocms_cluster">
    BalancerMember http://127.0.0.1:8080
    BalancerMember http://127.0.0.1:8081
    BalancerMember http://127.0.0.1:8082 status=+H

    ProxySet lbmethod=bybusyness
</Proxy>

<VirtualHost *:443>
    ServerName example.com

    # ... SSL configuration same as above ...

    ProxyPreserveHost On
    ProxyPass / balancer://ocms_cluster/
    ProxyPassReverse / balancer://ocms_cluster/
</VirtualHost>
```

Enable load balancing modules:

```bash
sudo a2enmod proxy_balancer
sudo a2enmod lbmethod_bybusyness
```

---

## Nginx Proxy Manager

Nginx Proxy Manager provides a web-based GUI for managing Nginx reverse proxies.

### Docker Installation

```yaml
# docker-compose.yml
version: '3.8'
services:
  nginx-proxy-manager:
    image: 'jc21/nginx-proxy-manager:latest'
    restart: unless-stopped
    ports:
      - '80:80'
      - '443:443'
      - '81:81'  # Admin panel
    volumes:
      - ./data:/data
      - ./letsencrypt:/etc/letsencrypt
```

```bash
docker-compose up -d
```

Default credentials: `admin@example.com` / `changeme`

### Configuration Steps

1. **Access Admin Panel**
   - Navigate to `http://your-server:81`
   - Log in with default credentials
   - Change password when prompted

2. **Add Proxy Host**
   - Click **Hosts > Proxy Hosts > Add Proxy Host**

3. **Details Tab**
   | Field | Value |
   |-------|-------|
   | Domain Names | `example.com`, `www.example.com` |
   | Scheme | `http` |
   | Forward Hostname/IP | `127.0.0.1` (or container name if using Docker) |
   | Forward Port | `8080` |
   | Block Common Exploits | Enabled |
   | Websockets Support | Enabled |

4. **SSL Tab**
   | Field | Value |
   |-------|-------|
   | SSL Certificate | Request a new SSL Certificate |
   | Force SSL | Enabled |
   | HTTP/2 Support | Enabled |
   | HSTS Enabled | Enabled (optional) |

5. **Advanced Tab** (Custom Nginx Configuration)

   Add the following for optimal performance:

   ```nginx
   # Client body size for file uploads
   client_max_body_size 100M;

   # Static asset caching
   location /static/ {
       proxy_pass http://127.0.0.1:8080;
       expires 1y;
       add_header Cache-Control "public, immutable";
   }

   location /themes/ {
       proxy_pass http://127.0.0.1:8080;
       expires 1y;
       add_header Cache-Control "public, immutable";
   }

   location /uploads/ {
       proxy_pass http://127.0.0.1:8080;
       expires 30d;
       add_header Cache-Control "public";
   }

   # Health check without logging
   location /health {
       proxy_pass http://127.0.0.1:8080;
       access_log off;
   }
   ```

6. Click **Save**

### Docker Network Configuration

If running oCMS in Docker alongside Nginx Proxy Manager:

```yaml
# docker-compose.yml
version: '3.8'

services:
  ocms:
    build: .
    stop_grace_period: 60s  # the app drains requests for up to 30 seconds on SIGTERM, then shuts down
    environment:
      - OCMS_SESSION_SECRET=${OCMS_SESSION_SECRET}  # e.g. from `openssl rand -base64 32`; placeholder values are rejected
      - OCMS_SERVER_HOST=0.0.0.0
      - OCMS_ENV=production
      - OCMS_TRUSTED_PROXIES=172.16.0.0/12  # Docker's default bridge ranges; narrow to the proxy_network subnet
    volumes:
      - ./data:/app/data
      - ./uploads:/app/uploads
    networks:
      - proxy_network

  nginx-proxy-manager:
    image: 'jc21/nginx-proxy-manager:latest'
    ports:
      - '80:80'
      - '443:443'
      - '81:81'
    volumes:
      - ./npm-data:/data
      - ./letsencrypt:/etc/letsencrypt
    networks:
      - proxy_network

networks:
  proxy_network:
    driver: bridge
```

In Nginx Proxy Manager, use `ocms` as the Forward Hostname (container name).

---

## SSL Certificates with Let's Encrypt

### Certbot for Nginx

```bash
# Install Certbot
sudo apt install certbot python3-certbot-nginx

# Obtain certificate
sudo certbot --nginx -d example.com -d www.example.com

# Auto-renewal (usually configured automatically)
sudo systemctl enable certbot.timer
```

### Certbot for Apache

```bash
# Install Certbot
sudo apt install certbot python3-certbot-apache

# Obtain certificate
sudo certbot --apache -d example.com -d www.example.com
```

---

## Security Headers

oCMS already sends `Content-Security-Policy`, `Strict-Transport-Security` (production), `X-Frame-Options`, `X-Content-Type-Options`, `X-XSS-Protection`, `Referrer-Policy`, `Permissions-Policy`, `Cross-Origin-Opener-Policy` and `Cross-Origin-Resource-Policy` on its responses, so the proxy does not need to add them. Avoid duplicating headers between the proxy and the application. In particular, do not add a `Content-Security-Policy` at the proxy: browsers enforce every policy they receive, so it would block the hosts that active modules (hCaptcha, analytics, ...) add to oCMS's own policy.

The headers below are only useful for responses the proxy serves itself, such as static files delivered straight from disk:

### Nginx

```nginx
# Security headers
add_header X-Frame-Options "SAMEORIGIN" always;
add_header X-Content-Type-Options "nosniff" always;
add_header X-XSS-Protection "0" always;
add_header Referrer-Policy "strict-origin-when-cross-origin" always;
add_header Permissions-Policy "camera=(), microphone=(), geolocation=()" always;
```

### Apache

```apache
Header always set X-Frame-Options "SAMEORIGIN"
Header always set X-Content-Type-Options "nosniff"
Header always set X-XSS-Protection "0"
Header always set Referrer-Policy "strict-origin-when-cross-origin"
Header always set Permissions-Policy "camera=(), microphone=(), geolocation=()"
```

### HSTS Preload

oCMS emits `Strict-Transport-Security` in production with `max-age=31536000; includeSubDomains` by default. This protects every *returning* visitor from HTTPS downgrade attacks, but new visitors remain exposed on their first connection until the header arrives.

The [HSTS preload list](https://hstspreload.org) closes that gap: major browsers ship with the list baked in, so the first connection is already forced to HTTPS. To submit your domain:

1. Own the domain and serve a valid HTTPS certificate on the apex and all subdomains.
2. Set `OCMS_HSTS_PRELOAD=true` before starting oCMS in production. oCMS then emits the header as `max-age=31536000; includeSubDomains; preload`, which is the form `hstspreload.org` requires.
3. Verify the header is present on the apex:
   ```sh
   curl -sI https://example.com | grep -i strict-transport-security
   ```
4. Submit the domain at <https://hstspreload.org>. Acceptance typically takes a few weeks.

**Warning**: preload entries are effectively permanent. Removal requires a separate request and a 6–12 week propagation window during which the domain is still pinned to HTTPS in older browsers. Do not enable preload until you are certain every subdomain has a valid TLS certificate.

---

## Troubleshooting

### Common Issues

**502 Bad Gateway**
- oCMS is not running or crashed
- Wrong backend port configured
- Check: `curl http://127.0.0.1:8080/health`

**504 Gateway Timeout**
- oCMS taking too long to respond
- Increase proxy timeout values
- Check server resources (CPU, memory)

**413 Request Entity Too Large**
- File upload exceeds `client_max_body_size`
- Increase the limit in proxy configuration

**Mixed Content Warnings**
- `X-Forwarded-Proto` header not set, or the proxy is not listed in `OCMS_TRUSTED_PROXIES` (oCMS ignores the header from any other peer when resolving a page's origin)
- Ensure proxy passes `https` scheme
- Set `site_url` (or `OCMS_SITE_URL`) to the `https://` origin; without it, absolute URLs are built from the request and use the connection's scheme

### Verify Proxy Headers

Check that oCMS receives correct headers:

```bash
# Check logs or add debug endpoint
curl -v https://example.com/health
```

The `X-Real-IP` and `X-Forwarded-For` headers should contain the client's real IP, and the proxy's address must be listed in `OCMS_TRUSTED_PROXIES` for oCMS to use them.

### Health Check Monitoring

Set up monitoring with the `/health` endpoint:

```bash
# Simple health check
curl -sf http://127.0.0.1:8080/health || echo "oCMS is down!"

# With timeout
curl -sf --max-time 5 https://example.com/health
```

---

## Performance Tips

1. **Enable HTTP/2**: Modern browsers benefit from HTTP/2 multiplexing
2. **Gzip Compression**: oCMS handles compression; avoid double-compression at proxy
3. **Connection Keepalive**: Reduces connection overhead for repeated requests
4. **Static Asset Caching**: Long cache times for versioned assets
5. **Health Check Frequency**: Don't check too frequently (every 30s is usually sufficient)

## Next Steps

- [Webhooks Configuration](webhooks.md) - Set up event notifications
- [Multi-Language Setup](multi-language.md) - Configure multiple languages
- [Import/Export Guide](import-export.md) - Backup and migrate content
