import { z } from 'zod';

export const GatewaySourcesSchema = z.enum(['vpngate', 'socks5', 'both']);
export const GatewayStatusSchema = z.enum(['active', 'degraded', 'down', 'creating', 'failed']);
export const ExitKindSchema = z.enum(['vpngate', 'socks5']);
export const ExitStatusSchema = z.enum(['active', 'probing', 'failed', 'disabled']);

export const ExitSchema = z
  .object({
    id: z.number().optional(),
    gatewayId: z.number().optional(),
    exitId: z.string(),
    kind: ExitKindSchema,
    label: z.string().optional(),
    country: z.string().optional(),
    region: z.string().optional(),
    city: z.string().optional(),
    exitIp: z.string().optional(),
    vlessPort: z.number().optional(),
    hy2Port: z.number().optional(),
    status: ExitStatusSchema,
    latencyMs: z.number().optional(),
    speedBps: z.number().optional(),
    hosting: z.boolean().optional(),
    lastProbeAt: z.number().optional(),
    jobKind: z.string().optional(),
    jobError: z.string().optional(),
  })
  .loose();

export const GatewaySchema = z
  .object({
    id: z.number(),
    country: z.string(),
    label: z.string().optional(),
    sources: GatewaySourcesSchema,
    targetExits: z.number(),
    enable: z.boolean().optional(),
    status: GatewayStatusSchema,
    jobError: z.string().optional(),
    exits: z.array(ExitSchema).optional(),
  })
  .loose();

export const GatewayListSchema = z.array(GatewaySchema);
export const ExitListSchema = z.array(ExitSchema);

export const ExitTestResultSchema = z
  .object({
    success: z.boolean(),
    delay: z.number().optional(),
    latencyMs: z.number().optional(),
    exitIp: z.string().optional(),
    country: z.string().optional(),
    error: z.string().optional(),
  })
  .loose();

export const GatewayFormSchema = z.object({
  id: z.number().optional(),
  country: z.string().trim().length(2, 'pages.gateways.toasts.fillRequired'),
  label: z.string().optional(),
  sources: GatewaySourcesSchema,
  targetExits: z.number().int().min(1, 'pages.gateways.targetExitsRange'),
  enable: z.boolean(),
});

export const Socks5ExitSchema = z
  .object({
    id: z.string(),
    country: z.string(),
    region: z.string().optional(),
    city: z.string().optional(),
    host: z.string(),
    port: z.number(),
    scheme: z.string().optional(),
    hintExitIp: z.string().optional(),
    inUse: z.boolean(),
  })
  .loose();
export const Socks5ExitListSchema = z.array(Socks5ExitSchema);

export const Socks5ExitInputSchema = z.object({
  proxyUrl: z.string(),
  country: z.string(),
  region: z.string(),
  city: z.string(),
});

export const Socks5ImportResultSchema = z
  .object({
    added: z.array(z.string()).nullable(),
    rejected: z.array(z.object({ index: z.number(), error: z.string() })).nullable(),
  })
  .loose();

export type GatewaySources = z.infer<typeof GatewaySourcesSchema>;
export type GatewayStatus = z.infer<typeof GatewayStatusSchema>;
export type ExitKind = z.infer<typeof ExitKindSchema>;
export type ExitStatus = z.infer<typeof ExitStatusSchema>;
export type Exit = z.infer<typeof ExitSchema>;
export type Gateway = z.infer<typeof GatewaySchema>;
export type ExitTestResult = z.infer<typeof ExitTestResultSchema>;
export type GatewayFormValues = z.infer<typeof GatewayFormSchema>;
export type Socks5Exit = z.infer<typeof Socks5ExitSchema>;
export type Socks5ExitInput = z.infer<typeof Socks5ExitInputSchema>;
export type Socks5ImportResult = z.infer<typeof Socks5ImportResultSchema>;
