const GATEWAY_TAG_RE = /^gw-([a-z]{2})(?:-|$)/i;

// gatewayCountryFromTag extracts the two-letter country code from a gw-<exitId>
// outbound tag, returning null for non-gateway tags.
export function gatewayCountryFromTag(tag: string): string | null {
  const match = GATEWAY_TAG_RE.exec(tag.trim());
  return match ? match[1].toUpperCase() : null;
}

export interface GatewayCountryGroup {
  country: string;
  tags: string[];
}

export function groupOutboundTagsByGatewayCountry(tags: string[]): {
  regular: string[];
  byCountry: GatewayCountryGroup[];
} {
  const regular: string[] = [];
  const grouped = new Map<string, string[]>();
  for (const tag of tags) {
    const country = gatewayCountryFromTag(tag);
    if (!country) {
      regular.push(tag);
      continue;
    }
    const bucket = grouped.get(country);
    if (bucket) bucket.push(tag);
    else grouped.set(country, [tag]);
  }
  const byCountry = [...grouped.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([country, list]) => ({ country, tags: list }));
  return { regular, byCountry };
}

// Country prefixes (e.g. "gw-us") match every exit of that country in Xray
// balancer selectors, even as exits are added or replaced.
export function gatewayCountrySelectors(
  tags: string[],
): Array<{ prefix: string; country: string }> {
  const countries = new Set<string>();
  for (const tag of tags) {
    const country = gatewayCountryFromTag(tag);
    if (country) countries.add(country);
  }
  return [...countries]
    .sort((a, b) => a.localeCompare(b))
    .map((country) => ({ prefix: `gw-${country.toLowerCase()}`, country }));
}
