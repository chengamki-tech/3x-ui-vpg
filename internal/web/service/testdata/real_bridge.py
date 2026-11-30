"""Run the REAL vpngate-bridge management API (gateway_api.py) with the Docker
and network probing layers replaced, so a panel client can be tested against
the bridge's actual HTTP behaviour (202 + /jobs, 409 reasons, JSON shapes).

usage: real_bridge.py BRIDGE_DIR STATE_DIR [PORT]   -> prints "READY <port> <token-file>"
env:   FIXTURE_PROBE_DELAY  seconds each probe takes (default 0), to simulate slow scans
"""
import os
import sys
import threading
import time
from contextlib import contextmanager
from pathlib import Path
from unittest.mock import patch

bridge_dir, state_dir = Path(sys.argv[1]), Path(sys.argv[2])
port = int(sys.argv[3]) if len(sys.argv) > 3 else 0
sys.path.insert(0, str(bridge_dir))

from vpngate_bridge.bridge import Client, Country, build_config  # noqa: E402
from vpngate_bridge.gateway_api import GatewayManager, gateway_api_server, load_or_create_token  # noqa: E402
from vpngate_bridge.pool import GatewayPool  # noqa: E402
from vpngate_bridge.ports import PortRegistry  # noqa: E402
from vpngate_bridge.selection import Blacklist, Measurement  # noqa: E402
from vpngate_bridge.socks5 import SocksExit  # noqa: E402
from vpngate_bridge.subscription import subscription  # noqa: E402

DELAY = float(os.environ.get('FIXTURE_PROBE_DELAY', '0'))
HINTS = ['8.8.4.4', '1.0.0.1', '1.0.0.2', '9.9.9.9', '149.112.112.112', '8.8.8.8', '1.1.1.1', '9.9.9.10',
         '208.67.222.222', '208.67.220.220', '4.2.2.1', '4.2.2.2', '64.6.64.6']
EXITS = [SocksExit(f'us-st-city{i + 1}-01', 'US', 'State', f'City{i + 1}', f'proxy{i + 1}.example.com',
                   1080, 'user', 'pass', HINTS[i]) for i in range(len(HINTS))]
BY_HOST = {exit.proxy_host: exit for exit in EXITS}


def measurement(ip):
    return Measurement('US', 'US', ip, False, (42.6,) * 3, 1_000_000, 0)


def fake_scan_socks5(exits, api_key, blocked, *, exclude_exits=(), **_):
    time.sleep(DELAY)
    return [(exit, measurement(exit.hint_exit_ip)) for exit in exits
            if exit.hint_exit_ip not in set(exclude_exits)]


def fake_probe(country, uptime, endpoint, api_key, proxy_auth=None):
    time.sleep(DELAY)
    return measurement(BY_HOST[endpoint.rsplit(':', 1)[0]].hint_exit_ip)


class FakeGateways:
    @contextmanager
    def open(self, candidate):
        yield '172.30.0.2:1080'


CLIENTS = [Client('client@example.com', 'bf000d23-0752-40b4-affe-68f7707a9661', 'long-private-password-client')]


def render_subscriptions():
    # The real renderer over the pool's live routes, as the service's provider does.
    countries = [Country(route.exit_id, '172.30.0.1', 31080, route.vless_port, route.hy2_port, route.country,
                         tcp_only=route.kind == 'socks5') for _, route in sorted(pool.routes().items())]
    config = build_config(countries, CLIENTS, '/cert.pem', '/key.pem')
    return {client.name: subscription(config, client.name, 'gw.example.com') for client in CLIENTS}


state_dir.mkdir(parents=True, exist_ok=True)
socks5_path = state_dir / 'socks5-exits.json'
socks5_path.write_text('[]')
os.chmod(socks5_path, 0o600)
pool = GatewayPool(FakeGateways(), PortRegistry(state_dir / 'ports.sqlite', 41000, 41999, set()), None, 0,
                   lambda routes: None, max_exits=0, max_exits_per_country=0)
manager = GatewayManager(pool, Blacklist(state_dir / 'blacklist.sqlite'),
                         fetcher=lambda: {}, socks5_loader=lambda: list(EXITS),
                         subscription_provider=render_subscriptions,
                         socks5_path=socks5_path)
token = load_or_create_token(state_dir / 'gateway-api.token')
server = gateway_api_server(port, token, manager)

with patch('vpngate_bridge.gateway_api.scan_ranked', return_value=[]), \
        patch('vpngate_bridge.gateway_api.scan_socks5', fake_scan_socks5), \
        patch('vpngate_bridge.pool.probe', fake_probe):
    threading.Thread(target=server.serve_forever, daemon=True).start()
    print(f'READY {server.server_port} {state_dir / "gateway-api.token"}', flush=True)
    sys.stdin.read()  # run until the parent closes stdin
