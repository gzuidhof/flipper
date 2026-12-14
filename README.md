
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./view/static/assets/logo-white.svg">
  <img width="210px" src="./view/static/assets/logo-black.svg">
</picture>

<br>
<br>
<br>


**Flipper** is a monitoring service that makes sure re-assignable IPs are always pointed at healthy hosts.

<br>

# Install
```shell
go install github.com/gzuidhof/flipper@latest
```

# Configure

First you will need to create a configuration file. You can use `yaml`, `toml` or `json`.

**`flipper.yaml`**
```yaml
# Configuration compatibility version number. Should always be 1.
version: 1

# Server is a http interface exposed by flipper.
# It serves a live status page at / showing server health, floating IP assignments and recent activity.
server: 
  enabled: false
  assets: 
  templates: 

# Groups are independently monitored. They each consist of some set of servers and floating IPs.
groups:
  - id: "some_group_id"
    display_name: "My Group Name"
    readonly: false # In readonly `flipper` will not take actions.
    provider: "hetzner" # "hetzner" or "scaleway".

    # How often should we talk to the cloud provider to look for changes w.r.t. the infra itself?
    poll_interval: 60s

    # How long to wait after applying a plan before allowing another plan. Default is 0 (disabled).
    post_plan_delay: 1s

    hetzner:
      api_token: "abc123" # Your Hetzner API token.
      project_id: 123456 # Your Hetzner's project ID (you can find it in the URL in the Hetzner dashboard).
      servers:
        # These label selectors are how you tell flipper which servers it should watch. 
        # See the label selector docs at https://docs.hetzner.cloud/#label-selector.
        label_selector: "environment=dev,role=loadbalancer,service=my-service"
      floating_ips:
        label_selector: "environment=dev,service=my-service"

    # For Scaleway, use `provider: "scaleway"` with this block instead of `hetzner`.
    # See "Scaleway" below and scaleway-flipper.example.yaml.
    # scaleway:
    #   access_key: "SCWXXXXXXXXXXXXXXXXX"
    #   secret_key: "..."
    #   project_id: "11111111-1111-1111-1111-111111111111"
    #   zones: ["fr-par-1", "fr-par-2", "fr-par-3"] # Zones of the servers, all in the region of the regional IPs.
    #   servers:
    #     tags: ["environment=dev", "role=loadbalancer"] # Resources must have all of these tags.
    #     exclude_tags: ["flipper_disable"] # Resources with any of these tags are ignored.
    #   floating_ips:
    #     tags: ["environment=dev", "role=floating-ip"]
    
    checks:
      - id: "some_health_check_id"
        display_name: "Some Endpoint Health Check"
        type: "https" # "http" or "https"

        # At what interval should the check be performed.
        interval: 2s 
        # How long do we wait for the HTTP endpoint to respond.
        timeout: 4s 

        # How many successive failed checks are required to mark a server as unhealthy.
        # Note that generally this means that only after `timeout * fall` time flipper will act on unhealthy resources.
        fall: 3 
        # How many successive successful checks are required to mark a server as healthy.
        rise: 2

        # Required for HTTPS TLS check: what host do we send along and expect to receive a valid TLS cert for?
        # This is optional for "http" checks.
        host: "example.com" 

        # Path for the HTTP request.
        path: "/some/endpoint"
        
        # The port to check, defaults to 80 for "http" and 443 for "https".
        port: 443

        # Defaults to "both", but can be "ipv4" or "ipv6".
        ip_version: "both"

# Heartbeat service: it will send a HTTP GET request to the specified URL with the given interval.
# This can be used in conjunction with a (cron) monitoring service like UptimeRobot to detect when Flipper itself
# stopped running.
heartbeat:
  enabled: true
  url: "https://heartbeat.uptimerobot.com/some-url"
  interval: 60s
  timeout: 10s

telemetry:
  logging:
    level: "info" # "debug", "info", "warn", "error".
    format: "json" # "json" or "text".

notifications:
  enabled: true
  targets:
    - type: "mattermost" # Only "mattermost" is currently supported. It *probably* also works for Slack webhooks.
      channel: "my_channel"
      url: https://mattermost.example.com/hooks/some-webhook-url
      
```

# Run

```shell
# Print help text.
flipper help

# Start flipper.
flipper --config /path/to/flipper.yaml monitor
```

# Dashboard

With the server enabled, Flipper serves a live dashboard at `http://localhost:9521/`. It shows every group's servers, their health checks and floating IPs as a list or a graph, with latency charts, the plans Flipper made and recent activity. It updates as the checks run.

```yaml
server:
  enabled: true
  # host: localhost # The default. Leave it empty to listen on all interfaces.
  # port: 9521
```

<img src="./docs/dashboard-graph.png" alt="The dashboard's graph view: floating IPs, the servers they point at, their health checks and latency" width="49%"> <img src="./docs/dashboard-server.png" alt="The details of an unhealthy server in the dark theme: its checks, latency chart and recent results" width="49%">

The dashboard has no login: anyone who can reach it sees your server names, IP addresses and check errors. Keep it on `localhost` or a private network, or put it behind a proxy that authenticates.

> [!NOTE]
> The dashboard code is LLM-generated: the `dashboard` package, its templates, styles and script in `view/`, and the hooks it uses in `monitor/hooks.go`.

# Name
**flip** is a short-hand for a **floating ip**.

# How does it work?

Flipper is shipped as a standalone binary you can run on any server.

It polls the cloud provider for the available floating IPs and the target servers periodically.

It performs health checks on an interval to all servers.

When a targeted server goes unhealthy it re-targets the floating IP to a different server. When it's healthy again, it will revert back to the original configuration.

## Floating IP targeting logic

Flipper generates a **deterministic** plan given the state of all the servers.

*The following rules define its behavior:*

* If all servers are unhealthy, all servers are to be considered healthy. Otherwise only healthy servers are considered.
* Floating IPs are planned in pairs: an IPv4 and an IPv6 with the same `resource_index` (see below) and location
  always target the same server.
* Targeting within a *location* is always preferred.  
  E.g. a floating IP in Hetzner `fsn1` will be targeted to a load balancer in Hetzner `fsn1` if there is at least one
  server in that location. Otherwise any server in the floating IP's network zone is used.
* Pair `i` has a home server: the server with `resource_index` `i`, else the `(i % N)`th of the `N` servers with a
  `resource_index`, healthy or not. A server failing doesn't change the home of other pairs.
* Pairs whose home server is unhealthy, and floating IPs without a `resource_index`, go to the healthy server with the
  fewest pairs, ordered by `resource_index` and then name. A pair moves back when its home server is healthy again.

These rules ensure that the amount of re-targets that happen is minimal to get to a even distribution.

### `resource_index`
There is a special label `resource_index` you can set on Floating IPs and servers to indicate the canonical mapping within the same location.

This is positive number that is used to minimize the amount of re-targeting when a server becomes healthy or unhealthy.

#### Why is this useful?
Imagine the following situation without `resource_index`:
```
🔥 server-0 unhealthy 
✅ server-1 healthy     <- floating-ip-0, floating-ip-3
✅ server-2 healthy     <- floating-ip-1
✅ server-3 healthy     <- floating-ip-2
```

Now `server-0` becomes healthy again. The new mapping will be

```
✅ server-0 unhealthy   <- floating-ip-0
✅ server-1 healthy     <- floating-ip-1
✅ server-2 healthy     <- floating-ip-2
✅ server-3 healthy     <- floating-ip-3
```

All the floating IPs changed!

By setting a `resource_index` label on the resources the diff be a lot smaller. This is the *before* situation with `resource_index` set.
```
🔥 server-0 unhealthy 
✅ server-1 healthy     <- floating-ip-0, floating-ip-1
✅ server-2 healthy     <- floating-ip-2
✅ server-3 healthy     <- floating-ip-3
```

### Pending server health
By default Flipper waits until it knows the health state of all servers before executing any plan.

## Supported cloud providers

* **Hetzner**: floating IPs and servers, selected with label selectors.
* **Scaleway**: regional IPAM IPs and Instances, selected with tags.

### Scaleway
Floating IPs are Scaleway regional IPs reserved in IPAM (IPv4 or IPv6), servers are Instances. A regional IP can move
to a server in any zone of its region. Reserve them in IPAM with source "Public regional IPs", or with:

```sh
scw ipam ip create region=fr-par source.regional=true tags.0=role=floating-ip
```

> [!WARNING]
> Scaleway's stable APIs can't attach regional IPs to Instances yet, so flipper moves them with the
> **alpha** Instance API (`v2alpha1`, `attach-ip` with `move_allowed`). Scaleway may change it without notice.
> Flipper ignores zonal IPAM IPs and legacy flexible IPs.

IPs and servers are selected by tags: a resource must have all `tags` (exact match) and none of the `exclude_tags`.
Flipper lists the project's regional IPs and the Instances in `zones` and matches tags itself. Scaleway tags are plain
strings, flipper gives a meaning to these `key=value` tags:

* `resource_index=<n>`: see [`resource_index`](#resource_index).
* `name=<name>`: display name for an IP, defaults to its address.
* `zone=<zone>`: zone an IP prefers, e.g. `zone=fr-par-3`. Without it, an IP has no preferred zone.

A server's location is its zone. An IP's location is the zone it prefers, else the region, never the zone of the server
it is currently attached to. The network zone of both is the region, so when no healthy server is left in an IP's
preferred zone, or the IP has none, flipper moves it to a server in any zone of the region. Give both IPs of a pair the
same `zone` tag, or none, so they stay together.
All `zones` must be in one region.

Health checks use the server's own public IPs, not the regional IPs attached to it. A routed IPv6 is a `/64` prefix
configured with SLAAC, flipper checks the address derived from the server's MAC address (EUI-64) in that prefix.

Scaleway provisions an attached regional IP as `manual`: it is routed to the server, but the OS does not configure it.
Every server should have all regional IPs it can receive configured, e.g. on the loopback interface.

The API key needs to list IPAM IPs and to list Instances and attach IPs to them in the project, e.g. the
`IPAMReadOnly` and `InstancesFullAccess` permission sets scoped to that project. At startup flipper checks that it can
list IPs and servers, also with the alpha API. A missing permission to attach shows up when it first moves an IP.


## Tips

* It's a good idea to run Flipper in a different availability region than the resources it is watching.
* Add a label like `flipper=active` to the `label_selectors` to allow yourself to toggle off checks and switching for resources.

# Development

## Lint
You can run the linter by installing [`golanci-lint`](https://golangci-lint.run/usage/install/) and running
```shell
golangci-lint run
```

## Release
Releases are built using goreleaser, see the [goreleaser.yml](./goreleaser.yml) file.

To mint a (test) release locally, install goreleaser and run
```shell
goreleaser --snapshot --skip=publish --clean
```

# License
[MIT](./LICENSE)
