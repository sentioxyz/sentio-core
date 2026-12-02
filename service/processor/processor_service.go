package processor

import (
	"context"
	"encoding/json"
	"sentioxyz/sentio-core/common/log"
	"sentioxyz/sentio-core/common/utils"
	commonerrors "sentioxyz/sentio-core/service/common/errors"
	commonmodels "sentioxyz/sentio-core/service/common/models"
	"sentioxyz/sentio-core/service/common/preloader"
	commonprotos "sentioxyz/sentio-core/service/common/protos"
	"sentioxyz/sentio-core/service/common/storagesystem"
	"sentioxyz/sentio-core/service/processor/driverjob"
	"sentioxyz/sentio-core/service/processor/models"
	"sentioxyz/sentio-core/service/processor/protos"
	"sentioxyz/sentio-core/service/processor/repository"
	"strconv"
	"time"

	"github.com/pkg/errors"
	"github.com/redis/go-redis/v9"
	"github.com/samber/lo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func NewService(
	processorRepo repository.ProcessorRepo,
	chainStateRepo repository.ChainStateRepo,
	driverJobManager driverjob.DriverJobManager,
	storageSystem storagesystem.FileStorageSystemInterface,
	processorFactory ProcessorFactory,
	lifecycleHook ProcessorLifecycleHook,
	redisClient *redis.Client,
) *Service {
	s := &Service{
		processorRepo:     processorRepo,
		chainStateRepo:    chainStateRepo,
		driverJobManager:  driverJobManager,
		redisClient:       redisClient,
		FileStorageSystem: storageSystem,
		processorFactory:  processorFactory,
		lifecycleHook:     lifecycleHook,
	}
	return s
}

type Service struct {
	protos.UnimplementedProcessorServiceServer
	protos.UnimplementedProcessorRuntimeServiceServer
	processorRepo     repository.ProcessorRepo
	chainStateRepo    repository.ChainStateRepo
	driverJobManager  driverjob.DriverJobManager
	redisClient       *redis.Client
	FileStorageSystem storagesystem.FileStorageSystemInterface
	processorFactory  ProcessorFactory
	lifecycleHook     ProcessorLifecycleHook
}

func (s *Service) GetProcessor(
	ctx context.Context,
	req *protos.GetProcessorRequest,
) (*protos.GetProcessorResponse, error) {
	if req.ProcessorId == "" {
		return nil, errors.Errorf("empty processor id")
	}
	processor, err := s.processorRepo.GetProcessor(ctx, req.GetProcessorId(), true)
	if err != nil {
		return nil, err
	}
	referencedProcessor, err := s.processorRepo.ResolveReferenceProcessor(ctx, processor)
	if err != nil {
		return nil, err
	}
	pb, err := referencedProcessor.ToPB(referencedProcessor)
	if err != nil {
		return nil, err
	}

	response := protos.GetProcessorResponse{
		Processor: pb,
	}
	return &response, nil
}

func (s *Service) GetProcessorWithProject(
	ctx context.Context,
	req *protos.GetProcessorRequest,
) (*protos.GetProcessorWithProjectResponse, error) {
	if req.ProcessorId == "" {
		return nil, errors.Errorf("empty processor id")
	}
	processor, err := s.processorRepo.GetProcessor(ctx, req.GetProcessorId(), true)
	if err != nil {
		return nil, errors.Wrapf(err, "get processor from db failed")
	}

	referencedProcessor, err := s.processorRepo.ResolveReferenceProcessor(ctx, processor)
	if err != nil {
		return nil, err
	}
	// convert to pb objects
	var response protos.GetProcessorWithProjectResponse

	if response.Processor, err = processor.ToPB(referencedProcessor); err != nil {
		return nil, errors.Wrapf(err, "convert processor model to pb object failed")
	}

	response.Project = processor.Project.ToPB()
	return &response, nil
}

// GetProjectVariables is internal interface, should return secret value
func (s *Service) GetProjectVariables(
	ctx context.Context,
	req *protos.GetProjectVariablesRequest,
) (*commonprotos.ProjectVariables, error) {
	vars, err := s.processorRepo.GetProjectVariables(ctx, req.ProjectId)
	if err != nil {
		return nil, err
	}
	result := &commonprotos.ProjectVariables{
		Variables: make([]*commonprotos.ProjectVariables_Variable, len(vars)),
		ProjectId: req.ProjectId,
	}
	for i, v := range vars {
		result.Variables[i] = v.ToPB(false)
	}
	return result, nil
}

func (s *Service) SetProcessorEntitySchema(ctx context.Context, req *protos.SetProcessorEntitySchemaRequest) (*emptypb.Empty, error) {
	err := s.processorRepo.WithTransaction(ctx, func(ctx context.Context) error {
		processor, err := s.processorRepo.GetProcessor(ctx, req.GetProcessorId(), false)
		if err != nil {
			return err
		}
		if req.GetSchema() == processor.EntitySchema {
			return nil
		}
		processor.EntitySchema = req.GetSchema()
		return s.processorRepo.SaveProcessor(ctx, processor)
	})
	return &emptypb.Empty{}, err
}

func (s *Service) GetProcessors(
	ctx context.Context,
	req *protos.GetProcessorsRequest,
) (*protos.GetProcessorsResponse, error) {
	if req.ProjectId == "" {
		return nil, errors.Errorf("empty project id")
	}
	processors, err := s.processorRepo.GetProcessors(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}

	response := protos.GetProcessorsResponse{}
	for _, processor := range processors {
		referenceProcessor, err := s.processorRepo.ResolveReferenceProcessor(ctx, &processor)
		if err != nil {
			return nil, err
		}
		var pb *protos.Processor

		if pb, err = processor.ToPB(referenceProcessor); err != nil {
			return nil, err
		}

		response.Processors = append(response.Processors, pb)
	}
	return &response, nil
}

func (s *Service) UpdateChainProcessorStatus(
	ctx context.Context,
	req *protos.UpdateChainProcessorStatusRequest,
) (*protos.UpdateChainProcessorStatusResponse, error) {
	var cs models.ChainState
	if err := cs.FromPB(req.ChainState, req.Id); err != nil {
		return nil, err
	}
	cs.ProcessorID = req.Id
	err := s.chainStateRepo.UpdateChainState(ctx, &cs)
	if err != nil {
		return nil, err
	}
	return &protos.UpdateChainProcessorStatusResponse{}, nil
}

func (s *Service) GetProcessorStatusV2(
	ctx context.Context,
	req *protos.GetProcessorStatusRequestV2,
) (*protos.GetProcessorStatusResponse, error) {
	project, err := s.processorRepo.PreLoadProject(ctx, req.GetProjectOwner(), req.GetProjectSlug())
	if project == nil || err != nil {
		return nil, status.Error(codes.NotFound, "project not found")
	}
	projectID := project.ID
	var processors []*models.Processor
	switch req.GetVersion() {
	case protos.GetProcessorStatusRequestV2_ACTIVE:
		processors, err = s.processorRepo.GetProcessorsByProjectAndVersionState(ctx, projectID, protos.ProcessorVersionState_ACTIVE)
	case protos.GetProcessorStatusRequestV2_PENDING:
		processors, err = s.processorRepo.GetProcessorsByProjectAndVersionState(ctx, projectID, protos.ProcessorVersionState_PENDING)
	default:
		processors, err = s.processorRepo.GetProcessorsByProjectAndVersionState(ctx, projectID)
	}
	if err != nil {
		return nil, err
	}
	return s.getProcessorStatus(ctx, processors)
}

func (s *Service) GetProcessorStatus(
	ctx context.Context,
	req *protos.GetProcessorStatusRequest,
) (*protos.GetProcessorStatusResponse, error) {
	return s.GetProcessorStatusInternal(ctx, req)
}

func (s *Service) GetProcessorStatusInternal(
	ctx context.Context,
	req *protos.GetProcessorStatusRequest,
) (*protos.GetProcessorStatusResponse, error) {
	if projectID := req.GetProjectId(); projectID != "" {
		// check if the project exists
		processors, err := s.processorRepo.GetProcessorsByProjectAndVersionState(ctx, projectID)
		if err != nil {
			return nil, err
		}
		return s.getProcessorStatus(ctx, processors)
	}
	if processorID := req.GetId(); processorID != "" {
		p, err := s.processorRepo.GetProcessor(ctx, processorID, true)
		if err != nil {
			return nil, err
		}
		return s.getProcessorStatus(ctx, []*models.Processor{p})
	}
	return nil, status.Error(codes.InvalidArgument, "either project_id or id must be provided")
}

func (s *Service) getProcessorStatus(
	ctx context.Context,
	processors []*models.Processor,
) (*protos.GetProcessorStatusResponse, error) {
	var err error
	response := protos.GetProcessorStatusResponse{
		Processors: make([]*protos.GetProcessorStatusResponse_ProcessorEx, len(processors)),
	}
	for i, processor := range processors {
		originProcessor := processor
		if len(originProcessor.ReferenceProjectID) > 0 && originProcessor.VersionState != int32(protos.ProcessorVersionState_OBSOLETE) {
			rp, err := s.processorRepo.ResolveReferenceProcessor(ctx, originProcessor)
			if err != nil {
				return nil, err
			}
			if rp == nil {
				continue
			}
			processor, err = s.processorRepo.GetProcessor(ctx, rp.ID, true)
			if err != nil {
				return nil, err
			}
		}
		var metaChain *models.ChainState
		var chainStates []*models.ChainState
		for _, state := range processor.ChainStates {
			if state.ChainID == "meta" {
				metaChain = state
				continue
			}
			chainStates = append(chainStates, state)
		}
		processorStatus := &protos.GetProcessorStatusResponse_ProcessorStatus{}

		var states []*protos.ChainState
		if metaChain == nil || (metaChain.State != int32(protos.ChainState_Status_ERROR) &&
			metaChain.State != int32(protos.ChainState_Status_UNKNOWN)) {
			if metaChain == nil {
				processorStatus.State = protos.GetProcessorStatusResponse_ProcessorStatus_STARTING
				if processor.VersionState == int32(protos.ProcessorVersionState_OBSOLETE) {
					processorStatus.State = protos.GetProcessorStatusResponse_ProcessorStatus_UNKNOWN
				}
			} else {
				processorStatus.State = protos.GetProcessorStatusResponse_ProcessorStatus_PROCESSING
			}
			if states, err = utils.MapSlice(chainStates,
				func(t *models.ChainState) (*protos.ChainState, error) {
					return t.ToPB()
				}); err != nil {
				return nil, err
			}
			// If processing, check if any chain is in error state.
			for _, state := range states {
				if state.Status.State == protos.ChainState_Status_ERROR {
					// 1 means processor error. Always show processor error.
					if processorStatus.State == protos.GetProcessorStatusResponse_ProcessorStatus_PROCESSING ||
						state.Status.ErrorRecord.NamespaceCode == 1 {
						processorStatus.State = protos.GetProcessorStatusResponse_ProcessorStatus_ERROR
						processorStatus.ErrorRecord = state.Status.ErrorRecord
					}
				}
			}
		} else {
			processorStatus.State = protos.GetProcessorStatusResponse_ProcessorStatus_ERROR
			processorStatus.ErrorRecord = metaChain.ErrorRecord.ToPB()
			if states, err = utils.MapSlice(chainStates,
				func(t *models.ChainState) (*protos.ChainState, error) {
					t.State = int32(protos.ChainState_Status_ERROR)
					t.ErrorRecord = metaChain.ErrorRecord
					return t.ToPB()
				}); err != nil {
				return nil, err
			}
		}
		var uploadedBy *commonprotos.UserInfo
		if processor.User != nil {
			uploadedBy = processor.User.ToUserInfo()
		}
		// fix processor status by driver job status
		if processorStatus.State != protos.GetProcessorStatusResponse_ProcessorStatus_UNKNOWN &&
			(processorStatus.State != protos.GetProcessorStatusResponse_ProcessorStatus_ERROR ||
				processorStatus.ErrorRecord.GetNamespace() != commonerrors.PROCESSOR) {
			if s.driverJobManager.IsProcessorRunning(processor.ID, int(processor.K8sClusterID)) {
				processorStatus.State = protos.GetProcessorStatusResponse_ProcessorStatus_PROCESSING
			} else {
				processorStatus.State = protos.GetProcessorStatusResponse_ProcessorStatus_STARTING
			}
		}
		// If processor is in error state, mark every chain in error.
		if processorStatus.State == protos.GetProcessorStatusResponse_ProcessorStatus_ERROR {
			for _, state := range states {
				if state.Status.State == protos.ChainState_Status_ERROR {
					continue
				}
				state.Status.State = protos.ChainState_Status_ERROR
			}
		}
		// If processor is starting, every chain state is queuing.
		if processorStatus.State == protos.GetProcessorStatusResponse_ProcessorStatus_STARTING {
			for _, state := range states {
				if state.Status.State == protos.ChainState_Status_ERROR {
					continue
				}
				state.Status.State = protos.ChainState_Status_QUEUING
			}
		}

		networkOverrides := make([]*protos.NetworkOverride, len(processor.NetworkOverrides))
		for i, no := range processor.NetworkOverrides {
			networkOverrides[i] = &protos.NetworkOverride{Chain: no.Chain, Host: no.Host}
		}
		response.Processors[i] = &protos.GetProcessorStatusResponse_ProcessorEx{
			States:                  states,
			ProcessorId:             originProcessor.ID,
			CodeHash:                processor.CodeHash,
			CommitSha:               processor.CommitSha,
			UploadedBy:              uploadedBy,
			UploadedAt:              timestamppb.New(processor.UploadedAt),
			ProcessorStatus:         processorStatus,
			Version:                 originProcessor.Version,
			CliVersion:              processor.CliVersion,
			SdkVersion:              processor.SdkVersion,
			GitUrl:                  processor.GitURL,
			VersionState:            protos.ProcessorVersionState(processor.VersionState),
			VersionLabel:            processor.VersionLabel,
			IpfsHash:                processor.IpfsHash,
			DebugFork:               processor.DebugFork,
			Warnings:                processor.Warnings,
			Pause:                   processor.Pause,
			PauseAt:                 timestamppb.New(processor.PauseAt),
			PauseReason:             processor.PauseReason,
			NetworkOverrides:        models.ParseNetworkOverrides(processor.NetworkOverrides),
			DriverVersion:           strconv.FormatInt(int64(processor.DriverVersion), 10),
			NumWorkers:              strconv.FormatInt(int64(processor.NumWorkers), 10),
			EntitySchema:            processor.EntitySchema,
			SnChainId:               string(processor.ChainID),
			SnRequiredChains:        []string(processor.RequiredChains),
			EntitySchemaVersion:     processor.EntitySchemaVersion,
			TimeseriesSchemaVersion: processor.TimeseriesSchemaVersion,
		}
		if originProcessor.ID != processor.ID {
			response.Processors[i].ReferenceProjectId = processor.ProjectID
		}
	}

	return &response, nil
}

func (s *Service) RemoveProcessor(
	ctx context.Context,
	req *protos.ProcessorIdRequest,
) (*protos.RemoveProcessorResponse, error) {
	processor, err := s.processorRepo.PreloadProcessor(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	if processor == nil {
		return nil, status.Errorf(codes.NotFound, "processor not found")
	}
	err = s.processorRepo.WithTransaction(ctx, func(ctx context.Context) error {
		return s.stopProcessor(ctx, req.Id)
	})
	if err != nil {
		return nil, err
	}
	if pb, err := processor.ToPB(nil); err != nil {
		return nil, err
	} else {
		resp := &protos.RemoveProcessorResponse{
			Deleted: pb,
		}
		return resp, nil
	}
}

func (s *Service) stopProcessor(
	ctx context.Context,
	id string,
) error {
	processor, err := s.processorRepo.GetProcessor(ctx, id, false)
	if err != nil {
		return err
	}
	if processor.ProjectID != "" {
		project, err := s.processorRepo.GetProjectByID(ctx, processor.ProjectID)
		if err != nil {
			return err
		}
		processor.Project = project
	}
	logger := log.WithContext(ctx)

	// skip delete job for reference processor
	if processor.ReferenceProjectID == "" {
		err = s.driverJobManager.DeleteJob(ctx, processor)
		if err != nil {
			logger.Errore(err)
			return err
		}
	}

	if err = s.processorRepo.ObsoleteProcessor(ctx, processor.ID); err != nil {
		return err
	}
	if err = s.notifyProcessorStopped(ctx, processor); err != nil {
		return err
	}
	return nil
}

const MaxObsoleteVersion = 10

func (s *Service) RestartProcessor(ctx context.Context, req *protos.GetProcessorRequest) (*emptypb.Empty, error) {
	processor, err := s.processorRepo.PreloadProcessor(ctx, req.ProcessorId)
	if err != nil {
		return nil, err
	}
	if processor == nil {
		return nil, status.Errorf(codes.NotFound, "processor not found")
	}
	if err := s.driverJobManager.RestartProcessorByID(ctx, processor.ID, int(processor.K8sClusterID)); err != nil {
		log.Infofe(err, "restart processor %q.%q.%d failed", processor.ProjectID, processor.ID, processor.Version)
	}
	if err := s.notifyProcessorStopped(ctx, processor); err != nil {
		return nil, err
	}

	if err := s.chainStateRepo.DeleteChainStatesByProcessor(ctx, processor.ID); err != nil {
		return nil, err
	}

	return &emptypb.Empty{}, nil
}

func (s *Service) SetVersionActive(ctx context.Context, req *protos.GetProcessorRequest) (*emptypb.Empty, error) {
	processor, err := s.processorRepo.PreloadProcessor(ctx, req.ProcessorId)
	if err != nil {
		return nil, err
	}
	if processor == nil {
		return nil, status.Errorf(codes.NotFound, "processor not found")
	}

	processor.VersionState = int32(protos.ProcessorVersionState_ACTIVE)
	err = s.processorRepo.WithTransaction(ctx, func(ctx context.Context) error {
		if err := s.activateProcessor(ctx, processor, false); err != nil {
			return err
		}
		return s.processorRepo.SaveProcessor(ctx, processor)
	})
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

func (s *Service) ActivatePendingVersion(ctx context.Context, req *protos.ActivatePendingRequest) (*emptypb.Empty, error) {
	project, err := s.processorRepo.PreLoadProject(ctx, req.GetProjectOwner(), req.GetProjectSlug())
	if project == nil || err != nil {
		return nil, status.Error(codes.NotFound, "project not found")
	}
	var processors []*models.Processor
	processors, err = s.processorRepo.GetProcessorsByProjectAndVersionState(ctx, project.ID, protos.ProcessorVersionState_PENDING)
	if err != nil {
		return nil, err
	}
	if len(processors) == 0 {
		return nil, status.Error(codes.NotFound, "no pending processor found")
	}
	// activate the latest pending processor
	latestProcessor := lo.MaxBy(processors, func(a, b *models.Processor) bool {
		return a.Version < b.Version
	})
	err = s.processorRepo.WithTransaction(ctx, func(ctx context.Context) error {
		latestProcessor.VersionState = int32(protos.ProcessorVersionState_ACTIVE)
		if err := s.activateProcessor(ctx, latestProcessor, false); err != nil {
			return err
		}
		return s.processorRepo.SaveProcessor(ctx, latestProcessor)
	})
	if err != nil {
		return nil, err
	}

	return &emptypb.Empty{}, nil
}

func (s *Service) activateProcessor(ctx context.Context, processor *models.Processor, upgrade bool) error {
	// Admission gate: run before any state changes so that blocking a bad new
	// version leaves currently-running versions untouched. On a non-nil error
	// the version is not started (and the hook is responsible for making the
	// held processor visible); it is not treated as a hard failure.
	if err := s.preActivateProcessor(ctx, processor); err != nil {
		log.WithContext(ctx).Warnfe(err, "processor %s activation blocked by pre-activate hook", processor.ID)
		return nil
	}

	var err error
	if processor.VersionState == int32(protos.ProcessorVersionState_PENDING) {
		// stop other pending versions
		pendingProcessors, err := s.processorRepo.GetProcessorsByProjectAndVersionState(
			ctx, processor.ProjectID, protos.ProcessorVersionState_PENDING)
		if err != nil {
			return err
		}
		pendingProcessors = lo.Filter(pendingProcessors, func(p *models.Processor, _ int) bool {
			return p.ID != processor.ID
		})
		for _, p := range pendingProcessors {
			err = s.obsoleteProcessor(ctx, p)
			if err != nil {
				return err
			}
		}
	} else if processor.VersionState == int32(protos.ProcessorVersionState_ACTIVE) {
		// stop other active versions
		activeProcessors, err := s.processorRepo.GetProcessorsByProjectAndVersionState(
			ctx, processor.ProjectID, protos.ProcessorVersionState_ACTIVE)
		if err != nil {
			return err
		}
		activeProcessors = lo.Filter(activeProcessors, func(p *models.Processor, _ int) bool {
			return p.ID != processor.ID
		})
		for _, p := range activeProcessors {
			err = s.obsoleteProcessor(ctx, p)
			if err != nil {
				return err
			}
		}

	}

	// clean up old versions
	obsoleteProcessors, err := s.processorRepo.GetObsoleteProcessors(ctx, processor.ProjectID)
	if err == nil && len(obsoleteProcessors) > MaxObsoleteVersion {
		for _, p := range obsoleteProcessors[MaxObsoleteVersion:] {
			if err = s.processorRepo.RemoveProcessor(ctx, p.ID); err != nil {
				return err
			}
		}
	}

	// start new version
	if processor.VersionState == int32(protos.ProcessorVersionState_PENDING) ||
		processor.VersionState == int32(protos.ProcessorVersionState_ACTIVE) {
		if err = s.driverJobManager.StartOrUpdateDriverJob(ctx, processor); err != nil {
			return err
		}
		if upgrade {
			if err := s.driverJobManager.RestartJob(ctx, processor); err != nil {
				return err
			}
		}
	}
	if processor.VersionState == int32(protos.ProcessorVersionState_ACTIVE) {
		s.saveStateHistory(ctx, processor.ID, models.ProcessorStateActionActive, "")
	}
	return s.notifyProcessorActivated(ctx, processor)
}

func (s *Service) obsoleteProcessor(ctx context.Context, p *models.Processor) error {
	p.VersionState = int32(protos.ProcessorVersionState_OBSOLETE)
	p.Pause = false
	err := s.stopProcessor(ctx, p.ID)
	if err != nil {
		return err
	}
	s.saveStateHistory(ctx, p.ID, models.ProcessorStateActionObsolete, "")
	return nil
}

func (s *Service) CreateOrUpdateProcessor(
	ctx context.Context,
	identity *commonmodels.Identity,
	project *commonmodels.Project,
	continueFrom int32,
	rollback map[string]uint64, // key may be '*', means all chains should roll back to the block
	numWorkers int32,
	sentioProperties models.SentioProcessorProperties,
	subgraphProperties models.SubgraphProcessorProperties,
	sentioNetworkProperties models.SentioNetworkProperties,
) (p *models.Processor, err error) {
	return s.processorFactory.CreateOrUpdateProcessor(
		ctx,
		identity,
		project,
		continueFrom,
		rollback,
		numWorkers,
		sentioProperties,
		subgraphProperties,
		sentioNetworkProperties,
		s.activateProcessor,
	)
}

func (s *Service) PauseProcessorInternal(ctx context.Context, req *protos.PauseProcessorRequest) (*emptypb.Empty, error) {
	return s.updateProcessorPause(ctx, req.ProcessorId, true, req.Reason, models.ReasonKindFromPB(req.ReasonKind), "")
}

func (s *Service) PauseProcessor(ctx context.Context, req *protos.PauseProcessorRequest) (*emptypb.Empty, error) {
	// Only the internal route may classify a pause; a user pause carries no
	// kind, so reject requests that try to specify one.
	if req.ReasonKind != protos.ReasonKind_UNSPECIFIED {
		return nil, status.Error(codes.InvalidArgument, "kind cannot be specified on this route")
	}
	return s.updateProcessorPause(ctx, req.ProcessorId, true, req.Reason, "", "")
}

// ResumeProcessor is the user-facing resume. It declares no kind, so per the
// resume matrix (models.CanResumePause) it can lift user and billing pauses
// but not a security or account-suspended pause.
func (s *Service) ResumeProcessor(ctx context.Context, req *protos.GetProcessorRequest) (*emptypb.Empty, error) {
	return s.updateProcessorPause(ctx, req.ProcessorId, false, "", "", "")
}

// ResumeProcessorInternal resumes a processor that was paused by the system
// (e.g. because the project was over quota), without any request identity.
//
// PrePauseStateId acts as a fence to guarantee consistency: the caller passes
// the id of the pause state history entry it observed, and the resume only
// proceeds if that entry is still the latest pause/resume action on the
// processor. If the user resumed and/or re-paused in between (or the system
// re-paused due to a new over-quota event), the fence no longer matches and the
// call is rejected with FailedPrecondition without doing anything. Intervening
// "active"/"obsolete" actions are ignored on purpose, as they do not represent
// a pause decision.
//
// The declared kind must also be allowed to resume the latest pause entry's
// kind (see models.CanResumePause): a security pause is only resumable by a
// security resume and an account-suspended pause only by an account-suspended
// resume, while a billing pause also accepts an unspecified resume, and
// kindless pause entries accept anything.
func (s *Service) ResumeProcessorInternal(ctx context.Context, req *protos.ResumeProcessorInternalRequest) (*emptypb.Empty, error) {
	return s.updateProcessorPause(ctx, req.ProcessorId, false, req.Reason, models.ReasonKindFromPB(req.ReasonKind), req.PrePauseStateId)
}

func (s *Service) updateProcessorPause(
	ctx context.Context,
	processorID string,
	pause bool,
	reason string,
	kind models.ProcessorReasonKind, // recorded on the history entry; on resume, checked against the matrix
	prePauseStateID string,
) (*emptypb.Empty, error) {
	_, logger := log.FromContext(ctx, "processor_id", processorID)

	var processor *models.Processor
	var noop bool
	// Validate (including the fence check) and flip the pause flag atomically so a
	// concurrent user pause/resume cannot slip in between the check and the save.
	err := s.processorRepo.WithTransaction(ctx, func(ctx context.Context) error {
		var err error
		// Read fresh inside the transaction (not PreloadProcessor, which may hand
		// back a processor loaded earlier in the request): the Pause check and the
		// save below must operate on the current persisted state.
		processor, err = s.processorRepo.GetProcessor(ctx, processorID, false)
		if err != nil {
			return err
		}
		if !processor.IsRunningVersion() {
			return status.Error(codes.InvalidArgument, "processor version state is not active or pending")
		}
		if len(processor.ReferenceProjectID) > 0 {
			return status.Error(codes.InvalidArgument, "reference processor can not be paused")
		}
		// Already in the desired state: nothing to do. Check this before the fence
		// so an already-resumed processor is a no-op success rather than a wasted
		// history lookup / spurious FailedPrecondition.
		if processor.Pause == pause {
			noop = true
			return nil
		}
		// Every resume goes through the fence so the kind matrix always applies
		// (a user resume carries no fence id and no kind, and must still not
		// lift e.g. a security pause); the id match itself is only enforced
		// when the caller observed a pause entry.
		if !pause {
			if err := s.checkPauseFence(ctx, processorID, prePauseStateID, kind); err != nil {
				return err
			}
		}
		if pause {
			processor.PauseAt = time.Now()
			processor.PauseReason = reason
			logger.Infof("Pause now")
		} else {
			logger.Infof("Resume now")
		}
		processor.Pause = pause
		if err := s.processorRepo.SaveProcessor(ctx, processor); err != nil {
			return err
		}
		action := models.ProcessorStateActionResume
		if pause {
			action = models.ProcessorStateActionPause
		}
		s.doSaveStateHistory(ctx, processorID, action, reason, kind)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if noop {
		return &emptypb.Empty{}, nil
	}

	if err := s.driverJobManager.StartOrUpdateDriverJob(ctx, processor); err != nil {
		log.Errorfe(err, "failed to update driverJob for processor %q", processorID)
		return nil, err
	}
	var hookErr error
	if pause {
		hookErr = s.notifyProcessorPaused(ctx, processor)
	} else {
		hookErr = s.notifyProcessorResumed(ctx, processor)
	}
	if hookErr != nil {
		return nil, hookErr
	}
	return &emptypb.Empty{}, nil
}

// checkPauseFence guards every resume: it enforces the resume kind matrix
// against the latest pause entry, and — when the caller observed a pause entry
// (prePauseStateID set) — that this entry is still the latest pause/resume
// action, i.e. nothing pause-related has happened since. "active"/"obsolete"
// entries are skipped because they do not change the pause state.
func (s *Service) checkPauseFence(
	ctx context.Context,
	processorID string,
	prePauseStateID string,
	kind models.ProcessorReasonKind,
) error {
	histories, err := s.processorRepo.ListProcessorStateHistory(ctx, processorID)
	if err != nil {
		return err
	}
	return verifyPauseFence(histories, prePauseStateID, kind)
}

// accountSuspendedResumeRejection is returned to anyone but the system trying to
// resume an account-suspended pause; users see it when they click resume.
const accountSuspendedResumeRejection = "the processor was paused because the account is suspended; " +
	"it will be resumed automatically once the account is active again"

// verifyPauseFence checks a resume against the processor's state history
// (ordered newest first). When the caller observed a pause entry
// (prePauseStateID is set), that entry must still be the latest pause/resume
// action — the history entry is immutable, so matching its id is the whole
// consistency signal. With or without a fence id, the declared resume kind
// must be allowed to resume the latest pause entry's kind (see
// models.CanResumePause); a processor paused without any pause entry (data
// predating the state history) carries no kind to enforce.
func verifyPauseFence(
	histories []models.ProcessorStateHistory,
	prePauseStateID string,
	kind models.ProcessorReasonKind,
) error {
	var latest *models.ProcessorStateHistory
	for i := range histories {
		action := histories[i].Action
		if action == models.ProcessorStateActionPause || action == models.ProcessorStateActionResume {
			latest = &histories[i]
			break
		}
	}
	if prePauseStateID != "" {
		// latest must be a pause (not a resume) whose id matches; if the latest
		// pause/resume is a resume or a different pause, the state has changed.
		if latest == nil ||
			latest.ID != prePauseStateID ||
			latest.Action != models.ProcessorStateActionPause {
			return status.Error(codes.FailedPrecondition, "processor pause state changed since observed")
		}
	}
	if latest != nil && latest.Action == models.ProcessorStateActionPause &&
		!models.CanResumePause(latest.ReasonKind, kind) {
		if latest.ReasonKind == models.ProcessorReasonKindAccountSuspended {
			return status.Error(codes.FailedPrecondition, accountSuspendedResumeRejection)
		}
		return status.Errorf(codes.FailedPrecondition,
			"reason kind mismatch: a %q pause is not resumable by a %q resume", latest.ReasonKind, kind)
	}
	return nil
}

func (s *Service) saveStateHistory(ctx context.Context, processorID string, action models.ProcessorStateAction, reason string) {
	s.doSaveStateHistory(ctx, processorID, action, reason, "")
}

func (s *Service) doSaveStateHistory(
	ctx context.Context,
	processorID string,
	action models.ProcessorStateAction,
	reason string,
	kind models.ProcessorReasonKind,
) {
	identity := preloader.PreLoadedIdentity(ctx)
	history := &models.ProcessorStateHistory{
		ProcessorID: processorID,
		Action:      action,
		Reason:      reason,
		ReasonKind:  kind,
	}
	if identity != nil {
		history.OperatorID = identity.GetUserID()
		history.OperatorSub = identity.Sub
	}
	if err := s.processorRepo.SaveProcessorStateHistory(ctx, history); err != nil {
		log.Errorfe(err, "failed to save processor state history for %q action %q", processorID, action)
	}
}

func (s *Service) preActivateProcessor(ctx context.Context, processor *models.Processor) error {
	if s.lifecycleHook == nil {
		return nil
	}
	return s.lifecycleHook.PreActivate(ctx, processor)
}

func (s *Service) notifyProcessorActivated(ctx context.Context, processor *models.Processor) error {
	if s.lifecycleHook == nil {
		return nil
	}
	return s.lifecycleHook.OnActivate(ctx, processor)
}

func (s *Service) notifyProcessorStopped(ctx context.Context, processor *models.Processor) error {
	if s.lifecycleHook == nil {
		return nil
	}
	return s.lifecycleHook.OnStop(ctx, processor)
}

func (s *Service) notifyProcessorPaused(ctx context.Context, processor *models.Processor) error {
	if s.lifecycleHook == nil {
		return nil
	}
	return s.lifecycleHook.OnPause(ctx, processor)
}

func (s *Service) notifyProcessorResumed(ctx context.Context, processor *models.Processor) error {
	if s.lifecycleHook == nil {
		return nil
	}
	return s.lifecycleHook.OnResume(ctx, processor)
}

func (s *Service) RunProcessor(ctx context.Context, req *protos.RunProcessorRequest) (*protos.Processor, error) {
	if err := CheckSDKVersion(req.SdkVersion); err != nil {
		return nil, err
	}
	var p *models.Processor
	project, err := s.processorRepo.GetProjectByID(ctx, req.ProjectId)
	if err != nil {
		return nil, err
	}

	err = s.processorRepo.WithTransaction(ctx, func(ctx context.Context) error {
		p = &models.Processor{
			ID:                      req.ProcessorId,
			UploadedAt:              req.CreatedAt.AsTime(),
			ProjectID:               project.ID,
			Project:                 project,
			K8sClusterID:            0,
			EntitySchemaVersion:     0,
			TimeseriesSchemaVersion: 0,
			DriverVersion:           1,
			NumWorkers:              req.NumWorkers,
			VersionState:            int32(protos.ProcessorVersionState_ACTIVE),
			TablePattern:            models.TablePattern(req.TablePattern),
			SentioProcessorProperties: models.SentioProcessorProperties{
				CliVersion: req.CliVersion,
				SdkVersion: req.SdkVersion,
				CodeURL:    req.CodeUrl,
				Debug:      req.Debug,
				Binary:     req.IsBinary,
			},
		}
		err := s.processorRepo.SaveProcessor(ctx, p)
		if err != nil {
			return err
		}
		if err = s.driverJobManager.StartOrUpdateDriverJob(ctx, p); err != nil {
			return err
		}
		return s.notifyProcessorActivated(ctx, p)
	})

	if err != nil {
		return nil, err
	}
	return p.ToPB(nil)
}

func (s *Service) StopProcessor(ctx context.Context, req *protos.StopProcessorRequest) (*emptypb.Empty, error) {
	err := s.stopProcessor(ctx, req.ProcessorId)
	return nil, err
}

func (s *Service) ReconcileProcessor(ctx context.Context, req *protos.ReconcileProcessorRequest) (*protos.ReconcileProcessorResponse, error) {
	running := s.driverJobManager.IsProcessorRunning(req.ProcessorId, 0)

	if running && !req.ForceRestart {
		return &protos.ReconcileProcessorResponse{
			Action: protos.ReconcileProcessorResponse_NONE,
		}, nil
	}

	if running && req.ForceRestart {
		if err := s.driverJobManager.RestartProcessorByID(ctx, req.ProcessorId, 0); err != nil {
			return nil, err
		}
		return &protos.ReconcileProcessorResponse{
			Action: protos.ReconcileProcessorResponse_RESTARTED,
		}, nil
	}

	// Swarm services missing — recreate from store
	processor, err := s.processorRepo.PreloadProcessor(ctx, req.ProcessorId)
	if err != nil {
		return nil, err
	}
	if processor == nil {
		return nil, status.Errorf(codes.NotFound, "processor %s not found in store", req.ProcessorId)
	}
	if err := s.driverJobManager.StartOrUpdateDriverJob(ctx, processor); err != nil {
		return nil, err
	}
	return &protos.ReconcileProcessorResponse{
		Action: protos.ReconcileProcessorResponse_CREATED,
	}, nil
}

func (s *Service) GetLogs(ctx context.Context, req *protos.GetLogsRequest) (*protos.GetLogsResponse, error) {
	until := ""
	if len(req.Until) > 0 {
		// Currently only support one cursor in Any
		if req.Until[0].GetStringValue() != "" {
			until = req.Until[0].GetStringValue()
		}
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}

	processor, err := s.processorRepo.PreloadProcessor(ctx, req.ProcessorId)
	if err != nil {
		return nil, err
	}
	if processor == nil {
		return nil, status.Errorf(codes.NotFound, "processor not found")
	}

	logs, nextUntil, err := s.driverJobManager.GetLogs(ctx, processor, limit, until, req.Query)
	if err != nil {
		return nil, err
	}

	pbLogs := make([]*protos.GetLogsResponse_Log, len(logs))
	for i, l := range logs {
		msg := l.Message()
		level := ""
		chainId := ""
		var attributes *structpb.Struct
		var data map[string]interface{}
		var ok bool
		if err := json.Unmarshal([]byte(msg), &data); err == nil {
			if msg, ok = data["message"].(string); ok {
				delete(data, "message")
			}
			if level, ok = data["level"].(string); ok {
				delete(data, "level")
			}
			if chain, ok := data["chain_id"].(string); ok {
				chainId = chain
				delete(data, "chain_id")
			}
			if _, ok = data["timestamp"].(string); ok {
				delete(data, "timestamp")
			}
			if len(data) > 0 {
				if attr, err := structpb.NewStruct(data); err == nil {
					attributes = attr
				}
			}
		}

		pbLogs[i] = &protos.GetLogsResponse_Log{
			Message:    msg,
			Timestamp:  timestamppb.New(l.Timestamp()),
			Level:      level,
			LogType:    l.Type(),
			ChainId:    chainId,
			Attributes: attributes,
		}
	}

	resp := &protos.GetLogsResponse{
		Logs: pbLogs,
	}
	if nextUntil != "" {
		resp.Until = []*commonprotos.Any{
			{
				AnyValue: &commonprotos.Any_StringValue{
					StringValue: nextUntil,
				},
			},
		}
	}

	return resp, nil
}
