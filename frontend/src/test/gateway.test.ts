import { describe, expect, it } from 'vitest';

import {
  ExitSchema,
  ExitTestResultSchema,
  GatewayFormSchema,
  GatewayListSchema,
  GatewaySchema,
  Socks5ExitSchema,
} from '@/schemas/gateway';
import type { Exit, Gateway } from '@/schemas/gateway';
import {
  gatewayCountryFromTag,
  gatewayCountrySelectors,
  groupOutboundTagsByGatewayCountry,
} from '@/lib/xray/gateway-tags';
import {
  exitJobState,
  formatLatencyMs,
  formatSpeedBps,
  gatewayCountries,
  gatewayExitDeleteUrl,
  gatewayExitSetEnableUrl,
  gatewayExitSwapUrl,
  gatewayExitTestUrl,
  jobErrorMessageKey,
  parseSocks5Lines,
  sortExitsByExitId,
} from '@/pages/gateways/gatewayUtils';

const validExit: Exit = {
  exitId: 'us-tx-houston-01',
  kind: 'socks5',
  label: 'US-TX-Houston-01',
  country: 'US',
  region: 'TX',
  city: 'Houston',
  exitIp: '23.246.184.30',
  vlessPort: 10001,
  hy2Port: 10002,
  status: 'active',
  latencyMs: 42,
  speedBps: 36_000_000,
  hosting: false,
};

const validGateway: Gateway = {
  id: 1,
  country: 'US',
  label: 'US Residential',
  sources: 'both',
  targetExits: 4,
  enable: true,
  status: 'active',
  exits: [validExit],
};

describe('GatewaySchema', () => {
  it('parses a valid gateway with exits', () => {
    const parsed = GatewaySchema.parse(validGateway);
    expect(parsed.country).toBe('US');
    expect(parsed.sources).toBe('both');
    expect(parsed.targetExits).toBe(4);
    expect(parsed.exits).toHaveLength(1);
    expect(parsed.exits?.[0].exitId).toBe('us-tx-houston-01');
  });

  it('parses a gateway without optional exits', () => {
    const { exits: _exits, ...withoutExits } = validGateway;
    expect(GatewaySchema.parse(withoutExits).exits).toBeUndefined();
  });

  it('rejects a gateway missing country', () => {
    const { country: _country, ...missing } = validGateway;
    expect(() => GatewaySchema.parse(missing)).toThrow();
  });

  it('rejects a gateway with a bad status', () => {
    expect(() => GatewaySchema.parse({ ...validGateway, status: 'halfway' })).toThrow();
  });

  it('rejects a gateway with a bad sources value', () => {
    expect(() => GatewaySchema.parse({ ...validGateway, sources: 'tor' })).toThrow();
  });

  it('parses a list of gateways', () => {
    expect(
      GatewayListSchema.parse([validGateway, { ...validGateway, id: 2, country: 'JP' }]),
    ).toHaveLength(2);
  });
});

describe('ExitSchema', () => {
  it('parses a valid exit', () => {
    const parsed = ExitSchema.parse(validExit);
    expect(parsed.kind).toBe('socks5');
    expect(parsed.latencyMs).toBe(42);
    expect(parsed.hosting).toBe(false);
  });

  it('rejects an exit missing exitId', () => {
    const { exitId: _exitId, ...missing } = validExit;
    expect(() => ExitSchema.parse(missing)).toThrow();
  });

  it('rejects an exit with a bad status', () => {
    expect(() => ExitSchema.parse({ ...validExit, status: 'ghost' })).toThrow();
  });

  it('rejects an exit with a bad kind', () => {
    expect(() => ExitSchema.parse({ ...validExit, kind: 'wireguard' })).toThrow();
  });
});

describe('ExitTestResultSchema', () => {
  it('parses a successful test result', () => {
    expect(ExitTestResultSchema.parse({ success: true, latencyMs: 87 })).toEqual({
      success: true,
      latencyMs: 87,
    });
  });

  it('parses the bridge delay field alongside latencyMs', () => {
    const parsed = ExitTestResultSchema.parse({
      success: true,
      delay: 42,
      latencyMs: 42,
      exitIp: '1.2.3.4',
      country: 'US',
    });
    expect(parsed.delay).toBe(42);
    expect(parsed.latencyMs).toBe(42);
    expect(parsed.country).toBe('US');
  });

  it('parses a failed test result with an error', () => {
    const parsed = ExitTestResultSchema.parse({ success: false, error: 'timeout' });
    expect(parsed.success).toBe(false);
    expect(parsed.error).toBe('timeout');
  });
});

describe('GatewayFormSchema', () => {
  const validForm = {
    country: 'US',
    label: 'US Residential',
    sources: 'both',
    targetExits: 4,
    enable: true,
  };

  it('parses a valid form with the Slice 1 defaults', () => {
    expect(GatewayFormSchema.parse(validForm)).toEqual(validForm);
  });

  it('rejects a country that is not a two-letter code', () => {
    expect(() => GatewayFormSchema.parse({ ...validForm, country: 'USA' })).toThrow();
    expect(() => GatewayFormSchema.parse({ ...validForm, country: '' })).toThrow();
  });

  it('requires a target exit count of at least 1 with no upper cap', () => {
    expect(() => GatewayFormSchema.parse({ ...validForm, targetExits: 0 })).toThrow();
    expect(() => GatewayFormSchema.parse({ ...validForm, targetExits: -1 })).toThrow();
    expect(GatewayFormSchema.parse({ ...validForm, targetExits: 10 }).targetExits).toBe(10);
    expect(GatewayFormSchema.parse({ ...validForm, targetExits: 11 }).targetExits).toBe(11);
    expect(GatewayFormSchema.parse({ ...validForm, targetExits: 25 }).targetExits).toBe(25);
  });
});

describe('gateway exit URL builders', () => {
  it('builds the swap URL for an exit', () => {
    expect(gatewayExitSwapUrl(3, 'us-tx-houston-01')).toBe(
      '/panel/api/gateways/3/exits/us-tx-houston-01/swap',
    );
  });

  it('builds the test URL for an exit', () => {
    expect(gatewayExitTestUrl(3, 'us-tx-houston-01')).toBe(
      '/panel/api/gateways/3/exits/us-tx-houston-01/test',
    );
  });

  it('builds the setEnable and delete URLs for an exit', () => {
    expect(gatewayExitSetEnableUrl(3, 'us-tx-houston-01')).toBe(
      '/panel/api/gateways/3/exits/us-tx-houston-01/setEnable',
    );
    expect(gatewayExitDeleteUrl(3, 'us-tx-houston-01')).toBe(
      '/panel/api/gateways/3/exits/us-tx-houston-01/del',
    );
  });

  it('encodes an exitId with path-unsafe characters', () => {
    expect(gatewayExitSwapUrl(1, 'us/ca 01')).toBe('/panel/api/gateways/1/exits/us%2Fca%2001/swap');
    expect(gatewayExitTestUrl(1, 'us/ca 01')).toBe('/panel/api/gateways/1/exits/us%2Fca%2001/test');
  });
});

describe('sortExitsByExitId', () => {
  const exits: Exit[] = [
    { ...validExit, exitId: 'us-wa-tukwila-03' },
    { ...validExit, exitId: 'us-tx-houston-01' },
    { ...validExit, exitId: 'us-mn-hutchinson-02' },
  ];

  it('sorts exits by exitId, not by array order', () => {
    expect(sortExitsByExitId(exits).map((exit) => exit.exitId)).toEqual([
      'us-mn-hutchinson-02',
      'us-tx-houston-01',
      'us-wa-tukwila-03',
    ]);
  });

  it('deleting a middle exit does not reorder the others', () => {
    const sorted = sortExitsByExitId(exits);
    const afterDelete = sortExitsByExitId(
      sorted.filter((exit) => exit.exitId !== 'us-tx-houston-01'),
    );
    expect(afterDelete.map((exit) => exit.exitId)).toEqual([
      'us-mn-hutchinson-02',
      'us-wa-tukwila-03',
    ]);
  });

  it('does not mutate the input array', () => {
    const input = [...exits];
    sortExitsByExitId(input);
    expect(input.map((exit) => exit.exitId)).toEqual([
      'us-wa-tukwila-03',
      'us-tx-houston-01',
      'us-mn-hutchinson-02',
    ]);
  });
});

describe('gatewayCountries', () => {
  it('merges the fallback list with gateway countries, deduped and sorted', () => {
    const countries = gatewayCountries([
      { ...validGateway, country: 'us' },
      { ...validGateway, id: 2, country: 'JP' },
    ] as Gateway[]);
    expect(countries).toContain('US');
    expect(countries).toContain('JP');
    expect(new Set(countries).size).toBe(countries.length);
    expect([...countries].sort((a, b) => a.localeCompare(b))).toEqual(countries);
  });
});

describe('formatSpeedBps', () => {
  it('formats Mbps, Kbps and missing values', () => {
    expect(formatSpeedBps(36_000_000)).toBe('36.0 Mbps');
    expect(formatSpeedBps(1500)).toBe('1.5 Kbps');
    expect(formatSpeedBps(0)).toBe('-');
    expect(formatSpeedBps(undefined)).toBe('-');
  });
});

describe('bridge job state on gateways and exits', () => {
  it('accepts a failed gateway with the bridge reason', () => {
    const parsed = GatewaySchema.parse({
      ...validGateway,
      status: 'failed',
      jobError: 'no_qualified_exit',
    });
    expect(parsed.status).toBe('failed');
    expect(parsed.jobError).toBe('no_qualified_exit');
  });

  it('tells a pending swap, a failed swap and an idle exit apart', () => {
    expect(exitJobState({ ...validExit, jobKind: 'swap', jobError: '' })).toBe('pending');
    expect(exitJobState({ ...validExit, jobKind: 'swap', jobError: 'no_standby' })).toBe('failed');
    expect(exitJobState({ ...validExit, jobKind: '', jobError: '' })).toBe('idle');
    expect(exitJobState(validExit)).toBe('idle');
  });

  it('maps known bridge reasons to their message and anything else to the generic one', () => {
    expect(jobErrorMessageKey('no_standby')).toBe('pages.gateways.jobErrors.no_standby');
    expect(jobErrorMessageKey('job_lost')).toBe('pages.gateways.jobErrors.job_lost');
    expect(jobErrorMessageKey('something_new')).toBe('pages.gateways.jobErrors.unrecognized');
  });
});

describe('formatLatencyMs', () => {
  // Regression: an exit the bridge never measured (latencyMs null -> 0) showed "0 ms".
  it('shows "-" for an unmeasured exit and rounds a real one', () => {
    expect(formatLatencyMs(0)).toBe('-');
    expect(formatLatencyMs(undefined)).toBe('-');
    expect(formatLatencyMs(42)).toBe('42 ms');
  });
});

describe('parseSocks5Lines', () => {
  it('reads link, country, region and a multi-word city; keeps source line numbers', () => {
    const parsed = parseSocks5Lines(
      [
        '# ur.io batch',
        'socks5://tok:x@crisp.example.com:7159 us ca San Diego',
        '',
        'socks5h://tok2:x@crisp.example.com:7160',
      ].join('\n'),
      'jp',
    );
    expect(parsed).toEqual([
      {
        line: 2,
        exit: {
          proxyUrl: 'socks5://tok:x@crisp.example.com:7159',
          country: 'US',
          region: 'CA',
          city: 'San Diego',
        },
      },
      {
        line: 4,
        exit: {
          proxyUrl: 'socks5h://tok2:x@crisp.example.com:7160',
          country: 'JP',
          region: '',
          city: '',
        },
      },
    ]);
  });

  it('reads https proxy links alongside socks5 links', () => {
    const parsed = parseSocks5Lines('https://tok:x@proxy.example.com:8443 us wa Seattle', 'JP');
    expect(parsed).toEqual([
      {
        line: 1,
        exit: {
          proxyUrl: 'https://tok:x@proxy.example.com:8443',
          country: 'US',
          region: 'WA',
          city: 'Seattle',
        },
      },
    ]);
    expect(
      Socks5ExitSchema.parse({
        id: 'us-wa-seattle-01',
        country: 'US',
        host: 'proxy.example.com',
        port: 8443,
        scheme: 'https',
        inUse: false,
      }).scheme,
    ).toBe('https');
  });
});

describe('gateway outbound tag helpers', () => {
  it('extracts country codes and groups gw-* tags by country', () => {
    expect(gatewayCountryFromTag('gw-us-ca-san-diego-01')).toBe('US');
    expect(gatewayCountryFromTag('gw-jp')).toBe('JP');
    expect(gatewayCountryFromTag('direct')).toBeNull();
    expect(gatewayCountryFromTag('gw')).toBeNull();

    const tags = ['direct', 'gw-us-id-boise-01', 'gw-jp', 'gw-us-tx-houston-01', 'blocked'];
    expect(groupOutboundTagsByGatewayCountry(tags)).toEqual({
      regular: ['direct', 'blocked'],
      byCountry: [
        { country: 'JP', tags: ['gw-jp'] },
        { country: 'US', tags: ['gw-us-id-boise-01', 'gw-us-tx-houston-01'] },
      ],
    });
    expect(gatewayCountrySelectors(tags)).toEqual([
      { prefix: 'gw-jp', country: 'JP' },
      { prefix: 'gw-us', country: 'US' },
    ]);
  });
});
