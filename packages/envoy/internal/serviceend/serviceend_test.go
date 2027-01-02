package serviceend_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/serviceend"
)

const (
	leakedPod = "0f7c1c0e-1111-4222-8333-00000000000a"
	soundPod  = "0f7c1c0e-1111-4222-8333-00000000000b"
	account   = "example-machine@example-project.iam.gserviceaccount.com"
)

var errSilent = errors.New("connection refused")

type answers func(ctx context.Context, about serviceend.Service) (serviceend.End, error)

type stub struct {
	mu     sync.Mutex
	answer answers
	asked  []serviceend.Service
}

func (s *stub) Ask(ctx context.Context, about serviceend.Service) (serviceend.End, error) {
	s.mu.Lock()
	s.asked = append(s.asked, about)
	answer := s.answer
	s.mu.Unlock()
	return answer(ctx, about)
}

func (s *stub) says(answer answers) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

func (s *stub) count(about serviceend.Service) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, one := range s.asked {
		if one == about {
			n++
		}
	}
	return n
}

func (s *stub) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.asked)
}

func nobodyEnded(context.Context, serviceend.Service) (serviceend.End, error) {
	return serviceend.End{}, nil
}

func silent(context.Context, serviceend.Service) (serviceend.End, error) {
	return serviceend.End{}, errSilent
}

func tooOld(context.Context, serviceend.Service) (serviceend.End, error) {
	return serviceend.End{}, fmt.Errorf("404: %w", serviceend.ErrTooOld)
}

func hangs(ctx context.Context, _ serviceend.Service) (serviceend.End, error) {
	<-ctx.Done()
	return serviceend.End{}, ctx.Err()
}

func ended(who serviceend.Service, at time.Time) answers {
	return func(_ context.Context, about serviceend.Service) (serviceend.End, error) {
		if about == who {
			return serviceend.End{Ended: true, At: at}, nil
		}
		return serviceend.End{}, nil
	}
}

func inBubble(t *testing.T, f func(t *testing.T, cipher *stub, checker *serviceend.Checker, logs *logtest.Buffer)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		cipher, logs := &stub{answer: nobodyEnded}, &logtest.Buffer{}
		f(t, cipher, serviceend.New(cipher, clock.Real(), slog.New(slog.NewTextHandler(logs, nil))), logs)
	})
}

func pod(uid string) serviceend.Service { return serviceend.Service{Pod: uid} }

func TestAnEndedPodStaysOutWhateverCipherSaysLater(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		cipher.says(ended(pod(leakedPod), time.Now()))
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), "another pod")
		for name, later := range map[string]answers{"that nobody ended": nobodyEnded, "nothing": silent, "nothing and hangs": hangs, "that it is too old": tooOld} {
			cipher.says(later)
			time.Sleep(2 * serviceend.KeptFor)
			require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now().Add(time.Hour)), serviceend.ErrEnded, "Cipher says %s", name)
			require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), "another pod, as Cipher says %s", name)
		}
		cipher.says(silent)
		time.Sleep(serviceend.SilenceLimit)
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded, "past the limit of the silence")
	})
}

func TestAnAnswerCountsFromTheMomentOfItsQuestion(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		require.NoError(t, checker.Judge(t.Context(), serviceend.Service{}, time.Time{}))
		cipher.says(func(ctx context.Context, about serviceend.Service) (serviceend.End, error) {
			time.Sleep(900 * time.Millisecond)
			return nobodyEnded(ctx, about)
		})
		sent := time.Now()
		require.NoError(t, checker.Judge(t.Context(), pod(leakedPod), sent))
		cipher.says(ended(pod(leakedPod), time.Now()))

		time.Sleep(time.Until(sent.Add(serviceend.KeptFor - time.Nanosecond)))
		require.NoError(t, checker.Judge(t.Context(), pod(leakedPod), sent))
		require.Equal(t, 1, cipher.count(pod(leakedPod)), "questions in the time of the first answer")
		time.Sleep(time.Nanosecond)
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), sent), serviceend.ErrEnded, "six seconds after the question, and 5.1 after its answer")
	})
}

func TestTheFirstCallOfAnEndedPodAfterAStartIsRefusedAlsoByASlowCipher(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		cipher.says(func(ctx context.Context, about serviceend.Service) (serviceend.End, error) {
			time.Sleep(900 * time.Millisecond)
			return ended(pod(leakedPod), time.Time{})(ctx, about)
		})
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded)
	})
}

func TestAnAccountsEndTakesItsOlderTokensAlone(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		machine := serviceend.Service{Account: account}
		end := time.Now().Truncate(time.Second)
		cipher.says(ended(machine, end))
		for name, issued := range map[string]time.Time{"before the end": end.Add(-time.Second), "at the end": end, "without an issue time": {}} {
			require.ErrorIs(t, checker.Judge(t.Context(), machine, issued), serviceend.ErrEnded, "a token from %s", name)
		}
		newer := end.Add(time.Second)
		require.NoError(t, checker.Judge(t.Context(), machine, newer), "a token from after the end")

		cipher.says(silent)
		time.Sleep(serviceend.KeptFor)
		require.NoError(t, checker.Judge(t.Context(), machine, newer), "the newer token while Cipher is silent")
		require.ErrorIs(t, checker.Judge(t.Context(), machine, end), serviceend.ErrEnded, "the older token while Cipher is silent")

		cipher.says(ended(machine, newer))
		time.Sleep(serviceend.KeptFor)
		require.ErrorIs(t, checker.Judge(t.Context(), machine, newer), serviceend.ErrEnded, "the newer token after the second end")
		require.NoError(t, checker.Judge(t.Context(), machine, newer.Add(time.Second)), "a token from after the second end")

		cipher.says(ended(machine, end))
		time.Sleep(serviceend.KeptFor)
		require.NoError(t, checker.Judge(t.Context(), machine, newer.Add(time.Second)), "the call that gets a late answer with the first end")
		require.ErrorIs(t, checker.Judge(t.Context(), machine, newer), serviceend.ErrEnded, "a token from the second end, after that answer")
	})
}

func TestACipherThatHangsHoldsCallsForOneSecondInSix(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		require.NoError(t, checker.Judge(t.Context(), serviceend.Service{}, time.Time{}))
		cipher.says(hangs)
		took := func() time.Duration {
			began := time.Now()
			if err := checker.Judge(t.Context(), pod(soundPod), began); err != nil {
				t.Errorf("a call while Cipher hangs: %v", err)
			}
			return time.Since(began)
		}
		for range 2 {
			sent := time.Now()
			joined := make(chan time.Duration)
			go func() {
				time.Sleep(400 * time.Millisecond)
				joined <- took()
			}()
			require.Equal(t, serviceend.AnswerWait, took(), "the call that asks")
			require.Equal(t, 600*time.Millisecond, <-joined, "a call that joins the question")
			for time.Since(sent) < serviceend.KeptFor {
				require.Zero(t, took(), "a call %s after the question", time.Since(sent))
				time.Sleep(time.Second)
			}
		}
		require.Equal(t, 2, cipher.count(pod(soundPod)), "questions in twelve seconds")
	})
}

func TestAServiceGetsInForTenMinutesAfterTheLastAnswer(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		nameless := serviceend.Service{}
		cipher.says(silent)
		for _, who := range []serviceend.Service{pod(soundPod), {Account: account}, nameless} {
			require.ErrorIs(t, checker.Judge(t.Context(), who, time.Now()), serviceend.ErrUnanswered, "%+v before the first answer", who)
		}
		require.False(t, checker.AnsweredOnce(), "a silent Cipher has not answered")

		time.Sleep(serviceend.KeptFor)
		cipher.says(func(ctx context.Context, about serviceend.Service) (serviceend.End, error) {
			time.Sleep(500 * time.Millisecond)
			return nobodyEnded(ctx, about)
		})
		sent := time.Now()
		require.NoError(t, checker.Judge(t.Context(), nameless, sent))
		require.True(t, checker.AnsweredOnce())
		cipher.says(silent)
		time.Sleep(time.Until(sent.Add(serviceend.SilenceLimit - time.Nanosecond)))
		for _, who := range []serviceend.Service{pod(soundPod), pod(leakedPod), {Account: account}, nameless} {
			require.NoError(t, checker.Judge(t.Context(), who, time.Now()), "%+v inside the ten minutes", who)
		}
		time.Sleep(time.Nanosecond)
		for _, who := range []serviceend.Service{pod(soundPod), {Account: account}, nameless} {
			require.ErrorIs(t, checker.Judge(t.Context(), who, time.Now()), serviceend.ErrUnanswered, "%+v after the ten minutes", who)
		}
		require.True(t, checker.AnsweredOnce(), "a later silence takes no answer back")

		cipher.says(nobodyEnded)
		time.Sleep(serviceend.KeptFor)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), "once Cipher answers again")
	})
}

func TestAQuietProgramAsksAboutItselfEachMinute(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		ctx, stop := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			checker.Run(ctx)
		}()
		own := serviceend.Service{}
		synctest.Wait()
		require.Equal(t, 1, cipher.count(own), "questions at the start")
		time.Sleep(11*time.Minute + time.Second)
		require.Equal(t, 12, cipher.count(own), "questions in eleven quiet minutes")

		cipher.says(silent)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), "the first call after the quiet minutes, into an outage")
		time.Sleep(time.Minute)
		before := cipher.count(own)
		time.Sleep(time.Minute)
		require.Equal(t, 10, cipher.count(own)-before, "questions in a minute of the outage")

		time.Sleep(serviceend.SilenceLimit)
		require.ErrorIs(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), serviceend.ErrUnanswered)
		cipher.says(nobodyEnded)
		time.Sleep(serviceend.KeptFor)
		cipher.says(silent)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), "a service once the program's own question is answered")
		stop()
		<-stopped
	})
}

func TestACipherThatIsTooOldLeavesTheProgramItsOwnCheck(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, logs *logtest.Buffer) {
		cipher.says(tooOld)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()))
		require.True(t, checker.AnsweredOnce(), "a Cipher that is too old has answered")
		cipher.says(silent)
		time.Sleep(2 * serviceend.SilenceLimit)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), "twenty silent minutes after a Cipher that is too old")

		cipher.says(nobodyEnded)
		time.Sleep(serviceend.TooOldInterval)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()))
		cipher.says(silent)
		time.Sleep(serviceend.SilenceLimit)
		require.ErrorIs(t, checker.Judge(t.Context(), pod(soundPod), time.Now()), serviceend.ErrUnanswered, "once a newer Cipher has answered, its silence counts")
		require.Equal(t, 1, strings.Count(logs.String(), "too old"), "%s", logs)
	})
}

func TestACipherThatIsTooOldIsAskedEveryFiveMinutesHoweverManyServicesCall(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		cipher.says(func(ctx context.Context, about serviceend.Service) (serviceend.End, error) {
			time.Sleep(100 * time.Millisecond)
			return tooOld(ctx, about)
		})
		ctx, stop := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { checker.Run(ctx) })
		const services = 20
		everyServiceCalls := func() {
			var calls sync.WaitGroup
			for i := range services {
				calls.Go(func() {
					if err := checker.Judge(t.Context(), pod(fmt.Sprintf("pod-%d", i)), time.Now()); err != nil {
						t.Errorf("pod-%d: %v", i, err)
					}
				})
			}
			calls.Wait()
		}
		for began := time.Now(); time.Since(began) < 15*time.Minute-time.Second; time.Sleep(time.Second) {
			everyServiceCalls()
		}
		require.Equal(t, 3, cipher.count(serviceend.Service{}), "questions about the program itself in fifteen minutes")
		require.Equal(t, 3, cipher.total(), "every question in fifteen minutes")

		cipher.says(ended(pod("pod-7"), time.Now()))
		time.Sleep(serviceend.TooOldInterval)
		for i := range services {
			err := checker.Judge(t.Context(), pod(fmt.Sprintf("pod-%d", i)), time.Now())
			if i == 7 {
				require.ErrorIs(t, err, serviceend.ErrEnded, "the ended pod once Cipher knows the question")
				continue
			}
			require.NoError(t, err, "pod-%d once Cipher knows the question", i)
		}
		stop()
		running.Wait()
	})
}

func TestACipherThatBecomesTooOldIsAskedAboutNoServiceAndItsKnownEndsStay(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		cipher.says(ended(pod(leakedPod), time.Now()))
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded)
		cipher.says(tooOld)
		time.Sleep(serviceend.KeptFor)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()))
		before := cipher.count(pod(soundPod))
		for began := time.Now(); time.Since(began) < serviceend.TooOldInterval; time.Sleep(time.Second) {
			require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()))
			require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded)
		}
		require.Equal(t, before, cipher.count(pod(soundPod)), "questions about a service after the first answer of a Cipher that is too old")
	})
}

func TestAnOlderCopyOfCipherHoldsNoServiceBackOnceANewerOneAnswers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		require.NoError(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()))
		cipher.says(func(ctx context.Context, about serviceend.Service) (serviceend.End, error) {
			if about == (serviceend.Service{}) {
				return nobodyEnded(ctx, about)
			}
			return tooOld(ctx, about)
		})
		time.Sleep(serviceend.KeptFor)
		require.NoError(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), "the older copy answers")
		cipher.says(ended(pod(leakedPod), time.Now()))
		time.Sleep(serviceend.KeptFor)
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded, "six seconds later, when a newer copy answers")
	})
}

func TestACheckerKeepsABoundedNumberOfQuestions(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		cipher.says(ended(pod(leakedPod), time.Now()))
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded)
		time.Sleep(serviceend.KeptFor)

		cipher.says(hangs)
		var calls sync.WaitGroup
		for i := range serviceend.MaxKept {
			calls.Go(func() {
				if err := checker.Judge(t.Context(), pod(fmt.Sprintf("pod-%d", i)), time.Now()); err != nil {
					t.Errorf("pod-%d: %v", i, err)
				}
			})
		}
		defer calls.Wait()
		synctest.Wait()
		began := time.Now()
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), began), "a call past the bound goes by the last answer")
		require.Zero(t, time.Since(began), "how long that call waited")
		require.Zero(t, cipher.count(pod(soundPod)), "its questions")
		calls.Wait()

		cipher.says(nobodyEnded)
		require.NoError(t, checker.Judge(t.Context(), pod(soundPod), time.Now()))
		require.Equal(t, 1, cipher.count(pod(soundPod)), "its questions once the others have ended")
		require.ErrorIs(t, checker.Judge(t.Context(), pod(leakedPod), time.Now()), serviceend.ErrEnded, "a full table drops no end")
	})
}

func TestACallerThatLeavesIsRefusedAndOneOutOfTimeIsNot(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, _ *logtest.Buffer) {
		require.NoError(t, checker.Judge(t.Context(), serviceend.Service{}, time.Time{}))
		cipher.says(func(ctx context.Context, about serviceend.Service) (serviceend.End, error) {
			select {
			case <-ctx.Done():
				return serviceend.End{}, ctx.Err()
			case <-time.After(900 * time.Millisecond):
				return serviceend.End{Ended: true, At: time.Now()}, nil
			}
		})
		leaving, leave := context.WithCancel(t.Context())
		left := make(chan error)
		go func() { left <- checker.Judge(leaving, pod(leakedPod), time.Now()) }()
		synctest.Wait()
		stayed := make(chan error)
		go func() { stayed <- checker.Judge(t.Context(), pod(leakedPod), time.Now()) }()
		leave()
		err := <-left
		require.ErrorIs(t, err, serviceend.ErrUnanswered)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorIs(t, <-stayed, serviceend.ErrEnded, "the question outlives the caller that sent it")

		short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		began := time.Now()
		require.NoError(t, checker.Judge(short, pod(soundPod), began), "a caller whose deadline passed goes by the last answer")
		require.Equal(t, 300*time.Millisecond, time.Since(began))
		time.Sleep(serviceend.AnswerWait)
	})
}

func TestASilentCipherIsLoggedOnceAMinute(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, cipher *stub, checker *serviceend.Checker, logs *logtest.Buffer) {
		cipher.says(silent)
		for range 30 {
			_ = checker.Judge(t.Context(), pod(soundPod), time.Now())
			time.Sleep(serviceend.KeptFor)
		}
		cipher.says(nobodyEnded)
		_ = checker.Judge(t.Context(), pod(soundPod), time.Now())
		require.Equal(t, 3, strings.Count(logs.String(), "did not say"), "lines of three silent minutes:\n%s", logs)
		require.Equal(t, 3, strings.Count(logs.String(), errSilent.Error()))
		require.Equal(t, 1, strings.Count(logs.String(), "says again"))
	})
}

func TestAProgramWithoutACipherRefusesNobody(t *testing.T) {
	t.Parallel()
	var none *serviceend.Checker
	require.NoError(t, none.Judge(t.Context(), pod(soundPod), time.Time{}))
	require.True(t, none.AnsweredOnce())
}
