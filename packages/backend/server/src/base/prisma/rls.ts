import { Prisma, PrismaClient } from '@prisma/client';
import { ClsServiceManager } from 'nestjs-cls';

export const CLS_RLS_USER_ID = 'CLS_RLS_USER_ID';
export const CLS_RLS_BYPASS = 'CLS_RLS_BYPASS';

export function setCurrentRlsUserId(userId: string | undefined) {
  const cls = ClsServiceManager.getClsService();
  if (cls?.isActive()) {
    cls.set(CLS_RLS_USER_ID, userId ?? '');
  }
}

export function getCurrentRlsUserId(): string {
  const cls = ClsServiceManager.getClsService();
  if (!cls?.isActive()) return '';
  return (cls.get<string>(CLS_RLS_USER_ID) ?? '').trim();
}

/**
 * Runs a Prisma callback inside a transaction with PostgreSQL RLS session variables
 * (`app.current_user_id`, `app.rls_bypass`) and non-superuser `nexio_app` role when active.
 */
export async function withRlsScope<T>(
  prisma: PrismaClient,
  options: { userId?: string; bypass?: boolean; enforceNonSuperuserRole?: boolean },
  fn: (tx: Prisma.TransactionClient) => Promise<T>
): Promise<T> {
  const userId = options.userId ?? getCurrentRlsUserId();
  const bypassFlag = options.bypass ? 'on' : 'off';

  return prisma.$transaction(async tx => {
    if (options.enforceNonSuperuserRole) {
      await tx.$executeRawUnsafe('SET LOCAL ROLE nexio_app');
    }
    await tx.$executeRaw`SELECT set_config('app.current_user_id', ${userId}, true), set_config('app.rls_bypass', ${bypassFlag}, true)`;
    return fn(tx);
  });
}

export async function withRlsBypass<T>(
  prisma: PrismaClient,
  fn: (tx: Prisma.TransactionClient) => Promise<T>
): Promise<T> {
  return withRlsScope(prisma, { bypass: true }, fn);
}
