import type { Exit, Gateway, Socks5ExitInput } from '@/schemas/gateway';

// Sort by ExitId, never by array index: deleting a middle exit must not
// reorder the others or shift their ports.
export function sortExitsByExitId(exits: Exit[]): Exit[] {
  return [...exits].sort((a, b) => a.exitId.localeCompare(b.exitId));
}

export type ExitJobState = 'idle' | 'pending' | 'failed';

// A bridge swap/re-enable runs in the background: jobKind alone means it is
// still running, jobError means it ended badly (the kind says which one).
export function exitJobState(exit: Exit): ExitJobState {
  if (exit.jobError) return 'failed';
  return exit.jobKind ? 'pending' : 'idle';
}

const KNOWN_JOB_ERRORS = [
  'no_standby',
  'no_qualified_exit',
  'exit_limit_reached',
  'exit_source_unavailable',
  'job_lost',
  'cancelled',
];

export function jobErrorMessageKey(code: string): string {
  return KNOWN_JOB_ERRORS.includes(code)
    ? `pages.gateways.jobErrors.${code}`
    : 'pages.gateways.jobErrors.unrecognized';
}

// The bridge reports null for an exit it has not measured since a restart;
// the panel stores that as 0, which is never a real latency.
export function formatLatencyMs(latencyMs?: number): string {
  if (typeof latencyMs !== 'number' || Number.isNaN(latencyMs) || latencyMs <= 0) return '-';
  return `${Math.round(latencyMs)} ms`;
}

export interface Socks5Line {
  line: number;
  exit: Socks5ExitInput;
}

// One exit per line: `<socks5 link> [country] [region] [city ...]`; blank
// lines and `#` comments are skipped. The bridge validates the link itself.
export function parseSocks5Lines(text: string, defaultCountry: string): Socks5Line[] {
  const out: Socks5Line[] = [];
  text.split(/\r?\n/).forEach((raw, index) => {
    const trimmed = raw.trim();
    if (!trimmed || trimmed.startsWith('#')) return;
    const [proxyUrl, country, region, ...city] = trimmed.split(/\s+/);
    out.push({
      line: index + 1,
      exit: {
        proxyUrl,
        country: (country || defaultCountry).toUpperCase(),
        region: (region ?? '').toUpperCase(),
        city: city.join(' '),
      },
    });
  });
  return out;
}

export function formatSpeedBps(speedBps?: number): string {
  if (typeof speedBps !== 'number' || Number.isNaN(speedBps) || speedBps <= 0) return '-';
  if (speedBps >= 1_000_000) return `${(speedBps / 1_000_000).toFixed(1)} Mbps`;
  if (speedBps >= 1_000) return `${(speedBps / 1_000).toFixed(1)} Kbps`;
  return `${speedBps} bps`;
}

// Slice 1 fallback: the panel has no /countries endpoint yet, so the picker
// lists the countries the gateways already cover plus the countries the
// bridge is known to support. Replace with the API list when it lands.
export const GATEWAY_COUNTRY_FALLBACK: readonly string[] = [
  'US',
  'JP',
  'KR',
  'DE',
  'FR',
  'GB',
  'NL',
  'CA',
  'SG',
  'AU',
  'BR',
  'CH',
  'SE',
  'NO',
  'IT',
  'ES',
  'MX',
  'IN',
  'TR',
  'PL',
  'CZ',
  'TW',
  'HK',
  'TH',
  'VN',
  'ID',
];

export function gatewayCountries(gateways: Gateway[]): string[] {
  const countries = new Set<string>(GATEWAY_COUNTRY_FALLBACK);
  for (const gateway of gateways) {
    if (gateway.country) countries.add(gateway.country.toUpperCase());
  }
  return [...countries].sort((a, b) => a.localeCompare(b));
}

export function countActiveExits(exits: Exit[]): number {
  return exits.filter((exit) => exit.status === 'active').length;
}

// Panel route builders for per-exit actions. The exitId is part of the path,
// so it is encoded; the swap/test contract is covered by gateway.test.ts.
export function gatewayExitSwapUrl(gatewayId: number, exitId: string): string {
  return `/panel/api/gateways/${gatewayId}/exits/${encodeURIComponent(exitId)}/swap`;
}

export function gatewayExitTestUrl(gatewayId: number, exitId: string): string {
  return `/panel/api/gateways/${gatewayId}/exits/${encodeURIComponent(exitId)}/test`;
}

export function gatewayExitSetEnableUrl(gatewayId: number, exitId: string): string {
  return `/panel/api/gateways/${gatewayId}/exits/${encodeURIComponent(exitId)}/setEnable`;
}

export function gatewayExitDeleteUrl(gatewayId: number, exitId: string): string {
  return `/panel/api/gateways/${gatewayId}/exits/${encodeURIComponent(exitId)}/del`;
}
