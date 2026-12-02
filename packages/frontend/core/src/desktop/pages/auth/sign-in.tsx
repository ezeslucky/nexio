import { notify } from '@nexio/component';
import { NexioOtherPageLayout } from '@nexio/component/nexio-other-page-layout';
import { SignInPageContainer } from '@nexio/component/auth-components';
import { SignInPanel } from '@nexio/core/components/sign-in';
import { SignInBackgroundArts } from '@nexio/core/components/sign-in/background-arts';
import type { AuthSessionStatus } from '@nexio/core/modules/cloud/entities/session';
import { useI18n } from '@nexio/i18n';
import { useCallback, useEffect } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';

import {
  RouteLogic,
  useNavigateHelper,
} from '../../../components/hooks/use-navigate-helper';

export const SignIn = ({
  redirectUrl: redirectUrlFromProps,
}: {
  redirectUrl?: string;
}) => {
  const t = useI18n();
  const navigate = useNavigate();
  const { jumpToIndex } = useNavigateHelper();
  const [searchParams] = useSearchParams();
  const redirectUrl = redirectUrlFromProps ?? searchParams.get('redirect_uri');

  const server = searchParams.get('server') ?? undefined;
  const error = searchParams.get('error');

  useEffect(() => {
    if (error) {
      notify.error({
        title: t['com.affine.auth.toast.title.failed'](),
        message: error,
      });
    }
  }, [error, t]);

  const handleClose = useCallback(() => {
    const params = new URLSearchParams(searchParams);
    params.set('guest', 'true');
    jumpToIndex(RouteLogic.REPLACE, {
      search: params.toString(),
    });
  }, [jumpToIndex, searchParams]);

  const handleAuthenticated = useCallback(
    (status: AuthSessionStatus) => {
      if (status === 'authenticated') {
        if (redirectUrl) {
          if (redirectUrl.toUpperCase() === 'CLOSE_POPUP') {
            window.close();
          }
          navigate(redirectUrl, {
            replace: true,
          });
        } else {
          navigate('/workspace', {
            replace: true,
          });
        }
      }
    },
    [navigate, redirectUrl]
  );

  const initStep = server ? 'addSelfhosted' : 'signIn';

  return (
    <SignInPageContainer>
      <div style={{ maxWidth: '420px', width: '100%', zIndex: 1 }}>
        <SignInPanel
          onSkip={handleClose}
          onAuthenticated={handleAuthenticated}
          initStep={initStep}
          server={server}
          redirectUrl={redirectUrl ?? undefined}
        />
      </div>
    </SignInPageContainer>
  );
};

export const Component = () => {
  return (
    <NexioOtherPageLayout>
      <SignInBackgroundArts />
      <SignIn />
    </NexioOtherPageLayout>
  );
};
