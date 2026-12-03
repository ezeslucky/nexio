import { quotaQuery } from '@nexio/graphql';
import type { UserQuotaStateSnapshot } from '@nexio/realtime';
import { Store } from '@toeverything/infra';
import { catchError, EMPTY } from 'rxjs';

import type { NbstoreService } from '../../storage';
import type { GraphQLService } from '../services/graphql';

function mapPlanNameToId(name: string): string {
  switch (name) {
    case 'Pro':
      return 'pro';
    case 'Lifetime Pro':
      return 'lifetime_pro';
    case 'AI':
      return 'ai';
    default:
      return 'free';
  }
}

export class UserQuotaStore extends Store {
  constructor(
    private readonly nbstoreService: NbstoreService,
    private readonly graphqlService?: GraphQLService
  ) {
    super();
  }

  async fetchUserQuotaState(
    abortSignal?: AbortSignal
  ): Promise<UserQuotaStateSnapshot> {
    try {
      const response = await this.nbstoreService.realtime.request(
        'user.quota-state.get',
        {},
        { signal: abortSignal, timeoutMs: 3000 }
      );
      return response.state;
    } catch (realtimeErr) {
      if (!this.graphqlService || abortSignal?.aborted) {
        throw realtimeErr;
      }

      const data = await this.graphqlService.gql({
        query: quotaQuery,
        context: {
          signal: abortSignal,
        },
      });

      if (!data.currentUser?.quota) {
        throw realtimeErr;
      }

      const { quota, quotaUsage } = data.currentUser;
      return {
        plan: mapPlanNameToId(quota.name),
        seatLimit: quota.memberLimit,
        blobLimit: quota.blobLimit,
        storageQuota: quota.storageQuota,
        usedStorageQuota: quotaUsage?.storageQuota ?? 0,
        historyPeriodSeconds: quota.historyPeriod,
        copilotActionLimit: undefined,
        unlimitedCopilot: false,
      };
    }
  }

  subscribeUserQuotaState() {
    return this.nbstoreService.realtime
      .subscribe('user.quota-state.changed', {})
      .pipe(catchError(() => EMPTY));
  }
}
