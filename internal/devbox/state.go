package devbox

import (
	"context"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// stateConfigMap lives in the box's namespace. The box reads BRANCH, COMMIT
// and CI_IMAGE from it as environment variables; the rest is the server's.
const stateConfigMap = "devbox-state"

type state struct {
	Enabled    bool
	Branch     string
	Commit     string // set = the box stays at this commit (CI image)
	Image      string // set = the app runs this image instead of the sources
	LastUsed   time.Time
	LastCommit string // last commit the box had
	Note       string // why the environment was switched off
	// Cleanup is set by every switch-off and cleared once everything is gone,
	// so that a quick turn_on does not keep the old database and box.
	Cleanup    bool
	DatabaseID string // UID of the database pod the app was started with
}

func (s state) data() map[string]string {
	return map[string]string{
		"ENABLED": strconv.FormatBool(s.Enabled), "BRANCH": s.Branch, "COMMIT": s.Commit, "CI_IMAGE": s.Image,
		"LAST_USED": s.LastUsed.UTC().Format(time.RFC3339), "LAST_COMMIT": s.LastCommit, "NOTE": s.Note,
		"CLEANUP": strconv.FormatBool(s.Cleanup), "DATABASE_ID": s.DatabaseID,
	}
}

func (e *Env) loadState(ctx context.Context) (state, error) {
	cm, err := e.kube.CoreV1().ConfigMaps(e.project.Box.Namespace).Get(ctx, stateConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return state{}, nil // never switched on
	}
	if err != nil {
		return state{}, err
	}
	d := cm.Data
	used, _ := time.Parse(time.RFC3339, d["LAST_USED"])
	return state{Enabled: d["ENABLED"] == "true", Branch: d["BRANCH"], Commit: d["COMMIT"], Image: d["CI_IMAGE"],
		LastUsed: used, LastCommit: d["LAST_COMMIT"], Note: d["NOTE"],
		Cleanup: d["CLEANUP"] == "true", DatabaseID: d["DATABASE_ID"]}, nil
}

// changeState reads the state, lets change edit it and writes it back when
// change returns true. Calls for one environment are serialized.
func (e *Env) changeState(ctx context.Context, change func(*state) (bool, error)) (state, error) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	st, err := e.loadState(ctx)
	if err != nil {
		return st, err
	}
	write, err := change(&st)
	if err != nil || !write {
		return st, err
	}
	cms := e.kube.CoreV1().ConfigMaps(e.project.Box.Namespace)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: stateConfigMap}, Data: st.data()}
	_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		_, err = cms.Create(ctx, cm, metav1.CreateOptions{})
	}
	return st, err
}

// touch records that somebody used the environment.
func (e *Env) touch(ctx context.Context) (state, error) {
	return e.changeState(ctx, func(s *state) (bool, error) {
		if !s.Enabled {
			return false, errOff
		}
		s.LastUsed = e.now()
		return true, nil
	})
}
