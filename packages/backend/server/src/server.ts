import { randomBytes } from 'node:crypto';
import { type IncomingMessage, request as httpRequest } from 'node:http';

import type { RawBodyRequest } from '@nestjs/common';
import { NestFactory } from '@nestjs/core';
import type { NestExpressApplication } from '@nestjs/platform-express';
import cookieParser from 'cookie-parser';
import { type NextFunction, type Request, type Response, raw } from 'express';
import graphqlUploadExpress from 'graphql-upload/graphqlUploadExpress.mjs';

import {
  ActionForbidden,
  AuthenticationRequired,
  NexioLogger,
  buildCorsAllowedOrigins,
  CacheInterceptor,
  CloudThrottlerGuard,
  Config,
  CORS_ALLOWED_HEADERS,
  CORS_ALLOWED_METHODS,
  CORS_EXPOSED_HEADERS,
  corsOriginCallback,
  getRequestTrackerId,
  GlobalExceptionFilter,
  normalizeServerPath,
  setCurrentRlsUserId,
  ThrottlerStorage,
  TooManyRequest,
  URLHelper,
} from './base';
import { SocketIoAdapter } from './base/websocket';
import { AuthGuard } from './core/auth';
import { PermissionAccess } from './core/permission';
import { TelemetryService } from './core/telemetry/service';
import { ServerRole } from './env';
import { serverTimingAndCache } from './middleware/timing';

const OneMB = 1024 * 1024;
const GO_WORKSPACE_ROUTE_RE =
  /^\/api(?:\/v1)?\/workspaces\/(?:init$|([^/]+)\/(?:modules|members|projects|issues|timelogs|sprints|labels|channels|messages|dms|chat|office|search|activity|notifications|calendar|crm|ats|integrations)(?:\/|$)|([^/]+)\/docs\/[^/]+\/(?:linked-issues|versions|comments)(?:\/|$))/;

function stripServerPrefix(url: string, serverPrefix: string): string {
  if (serverPrefix && url.startsWith(serverPrefix)) {
    const stripped = url.slice(serverPrefix.length);
    return stripped.startsWith('/') ? stripped : `/${stripped}`;
  }
  return url;
}

function sendUfeError(
  res: Response,
  err: AuthenticationRequired | ActionForbidden | TooManyRequest
) {
  res.status(err.status).json(err.toJSON());
}

function createGoWorkspaceProxy(
  app: NestExpressApplication,
  serverPath: string,
  internalProxySecret: string
) {
  const serverPrefix = normalizeServerPath(serverPath);
  const goPort = Number(process.env.NEXIO_GO_PORT || 3020);
  const config = app.get(Config);
  const authGuard = app.get(AuthGuard);
  const throttlerStorage = app.get(ThrottlerStorage);
  const permissionAccess = app.get(PermissionAccess, { strict: false });

  return async (req: Request, res: Response, next: NextFunction) => {
    if (!Number.isFinite(goPort) || goPort <= 0) {
      next();
      return;
    }

    const rawUrl = req.originalUrl || req.url || '/';
    const targetUrl = stripServerPrefix(rawUrl, serverPrefix);
    const pathname = targetUrl.split('?')[0] ?? '/';
    const match = GO_WORKSPACE_ROUTE_RE.exec(pathname);

    if (!match) {
      next();
      return;
    }

    let session;
    try {
      session = await authGuard.signIn(req, res, false);
    } catch {
      session = null;
    }

    if (!session?.user?.id) {
      sendUfeError(res, new AuthenticationRequired());
      return;
    }
    setCurrentRlsUserId(session.user.id);

    if (config.throttle.enabled) {
      const defaultThrottle = config.throttle.throttlers.default;
      const tracker = `throttler:proxy:${getRequestTrackerId(req)}`;
      const result = await throttlerStorage.increment(
        `${tracker};default`,
        defaultThrottle.ttl,
        defaultThrottle.limit,
        defaultThrottle.ttl,
        'default'
      );
      if (result.isBlocked) {
        res.setHeader('Retry-After', String(result.timeToBlockExpire));
        sendUfeError(res, new TooManyRequest());
        return;
      }
      res.setHeader('X-RateLimit-Limit', String(defaultThrottle.limit));
      res.setHeader(
        'X-RateLimit-Remaining',
        String(Math.max(0, defaultThrottle.limit - result.totalHits))
      );
      res.setHeader('X-RateLimit-Reset', String(result.timeToExpire));
    }

    const workspaceId = match[1] ?? match[2];
    if (workspaceId && workspaceId !== 'init') {
      try {
        await permissionAccess
          .user(session.user.id)
          .workspace(workspaceId)
          .assert('Workspace.Read');
      } catch {
        sendUfeError(res, new ActionForbidden());
        return;
      }
    }

    const rawBody = (req as RawBodyRequest<Request>).rawBody;
    let payload: Buffer | undefined;
    if (req.method !== 'GET' && req.method !== 'HEAD') {
      if (Buffer.isBuffer(rawBody)) {
        payload = rawBody;
      } else if (
        req.body !== undefined &&
        req.body !== null &&
        typeof req.body === 'object' &&
        Object.keys(req.body).length > 0
      ) {
        payload = Buffer.from(JSON.stringify(req.body));
      }
    }

    const headers: Record<string, string | string[]> = {};
    for (const [key, value] of Object.entries(req.headers)) {
      const lower = key.toLowerCase();
      if (
        value !== undefined &&
        lower !== 'host' &&
        lower !== 'content-length' &&
        lower !== 'transfer-encoding' &&
        lower !== 'x-nexio-proxy-secret' &&
        lower !== 'x-nexio-user-id' &&
        lower !== 'x-nexio-user-email' &&
        lower !== 'x-nexio-user-name'
      ) {
        headers[key] = value;
      }
    }
    headers['x-nexio-proxy-secret'] = internalProxySecret;
    headers['x-nexio-user-id'] = session.user.id;
    if (session.user.email) {
      headers['x-nexio-user-email'] = session.user.email;
    }
    if (session.user.name) {
      headers['x-nexio-user-name'] = session.user.name;
    }

    if (payload) {
      headers['content-length'] = String(payload.length);
      if (!headers['content-type']) {
        headers['content-type'] = 'application/json';
      }
    }

    const proxyReq = httpRequest(
      {
        hostname: '127.0.0.1',
        port: goPort,
        path: targetUrl,
        method: req.method,
        headers,
      },
      proxyRes => {
        res.status(proxyRes.statusCode ?? 502);
        for (const [key, value] of Object.entries(proxyRes.headers)) {
          if (
            value !== undefined &&
            key.toLowerCase() !== 'transfer-encoding'
          ) {
            res.setHeader(key, value);
          }
        }
        proxyRes.pipe(res);
      }
    );

    proxyReq.on('error', () => {
      if (!res.headersSent) {
        next();
      }
    });

    if (payload) {
      proxyReq.write(payload);
    }
    proxyReq.end();
  };
}

export function configureBodyParsers(
  app: NestExpressApplication,
  serverPath: string
) {
  const serverPrefix = normalizeServerPath(serverPath);
  app.use(
    `${serverPrefix}/api/copilot/chat/:sessionId/attachments/:key`,
    raw({
      limit: 20 * OneMB,
      type: () => true,
      verify: (req: RawBodyRequest<IncomingMessage>, _res, buffer) => {
        req.rawBody = buffer;
      },
    })
  );
  app.useBodyParser('raw', { limit: 100 * OneMB });
}

export async function run() {
  const { AppModule } = await import('./app.module');

  const app = await NestFactory.create<NestExpressApplication>(AppModule, {
    cors: false,
    rawBody: true,
    bodyParser: true,
    bufferLogs: true,
  });

  const config = app.get(Config);
  const serverPath = normalizeServerPath(config.server.path);
  configureBodyParsers(app, serverPath);

  const logger = app.get(NexioLogger);
  app.useLogger(logger);
  const url = app.get(URLHelper);
  let telemetry: TelemetryService | null = null;
  try {
    if (env.role !== ServerRole.Worker) {
      telemetry = app.get(TelemetryService, { strict: false });
    }
  } catch {
    telemetry = null;
  }

  const defaultAllowedOrigins = buildCorsAllowedOrigins(url);

  app.enableCors((req, callback) => {
    const requestPath = req.path ?? req.url ?? '';
    const appendedOrigins = telemetry?.getAllowedOrigins(requestPath) ?? [];
    const finalAllowedOrigins = appendedOrigins.length
      ? new Set([...defaultAllowedOrigins, ...appendedOrigins])
      : defaultAllowedOrigins;

    callback(null, {
      origin: (origin, originCallback) => {
        corsOriginCallback(
          origin,
          finalAllowedOrigins,
          blockedOrigin => {
            if (!appendedOrigins.length) {
              logger.warn(
                `Blocked CORS request from origin: ${blockedOrigin}`,
                { requestPath }
              );
            }
          },
          originCallback
        );
      },
      credentials: true,
      methods: CORS_ALLOWED_METHODS,
      allowedHeaders: CORS_ALLOWED_HEADERS,
      exposedHeaders: CORS_EXPOSED_HEADERS,
      maxAge: 86400,
      optionsSuccessStatus: 204,
    });
  });

  if (serverPath) {
    app.setGlobalPrefix(serverPath);
  }

  const internalProxySecret =
    process.env.NEXIO_INTERNAL_PROXY_SECRET || randomBytes(32).toString('hex');
  app.use(createGoWorkspaceProxy(app, serverPath, internalProxySecret));
  app.use(serverTimingAndCache);

  app.use(
    graphqlUploadExpress({
      maxFileSize: 100 * OneMB,
      maxFiles: 32,
    })
  );

  if (env.role === ServerRole.Worker) {
    app.useGlobalGuards(app.get(CloudThrottlerGuard));
  } else {
    app.useGlobalGuards(app.get(AuthGuard), app.get(CloudThrottlerGuard));
  }
  app.useGlobalInterceptors(app.get(CacheInterceptor));
  app.useGlobalFilters(new GlobalExceptionFilter(app.getHttpAdapter()));
  app.use(cookieParser());
  // only enable shutdown hooks in production
  // https://docs.nestjs.com/fundamentals/lifecycle-events#application-shutdown
  if (env.prod) {
    app.enableShutdownHooks();
  }

  const adapter = new SocketIoAdapter(app);
  app.useWebSocketAdapter(adapter);

  await app.listen(config.server.port, config.server.listenAddr);

  const formattedAddr = config.server.listenAddr.includes(':')
    ? `[${config.server.listenAddr}]`
    : config.server.listenAddr;

  logger.log(`Nexio Server is running in [${env.DEPLOYMENT_TYPE}] mode`);
  logger.log(`Listening on http://${formattedAddr}:${config.server.port}`);
  logger.log(`And the public server should be recognized as ${url.baseUrl}`);
  if (!env.prod) {
    logger.log(
      `API Documentation available at http://${formattedAddr}:${config.server.port}/api/docs`
    );
  }
}
