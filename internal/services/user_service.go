
package services

import (
    "errors"
    "strings"
    "sync"

    "github.com/adeebaharoon0807/MergeMind/internal/models"
)

var (
    ErrUserNotFound = errors.New("user not found")
    ErrInvalidUser  = errors.New("name and email are required")
)

type UserService struct {
    mu     sync.RWMutex
    users  map[uint]models.User
    nextID uint
}

func NewUserService() *UserService {
    return &UserService{
        users:  make(map[uint]models.User),
        nextID: 1,
    }
}

func (s *UserService) CreateUser(name, email string) (models.User, error) {
    name = strings.TrimSpace(name)
    email = strings.TrimSpace(email)

    if name == "" || email == "" {
        return models.User{}, ErrInvalidUser
    }

    s.mu.Lock()
    defer s.mu.Unlock()

    user := models.User{
        ID:    s.nextID,
        Name:  name,
        Email: email,
    }

    s.users[user.ID] = user
    s.nextID++

    return user, nil
}

func (s *UserService) GetUsers() []models.User {
    s.mu.RLock()
    defer s.mu.RUnlock()

    users := make([]models.User, 0, len(s.users))

    for _, user := range s.users {
        users = append(users, user)
    }

    return users
}

func (s *UserService) GetUserByID(id uint) (models.User, error) {
    s.mu.RLock()
    defer s.mu.RUnlock()

    user, exists := s.users[id]
    if !exists {
        return models.User{}, ErrUserNotFound
    }

    return user, nil
}

func (s *UserService) UpdateUser(id uint, name, email string) (models.User, error) {
    name = strings.TrimSpace(name)
    email = strings.TrimSpace(email)

    if name == "" || email == "" {
        return models.User{}, ErrInvalidUser
    }

    s.mu.Lock()
    defer s.mu.Unlock()

    user, exists := s.users[id]
    if !exists {
        return models.User{}, ErrUserNotFound
    }

    user.Name = name
    user.Email = email

    s.users[id] = user

    return user, nil
}

func (s *UserService) DeleteUser(id uint) error {
    s.mu.Lock()
    defer s.mu.Unlock()

    if _, exists := s.users[id]; !exists {
        return ErrUserNotFound
    }

    delete(s.users, id)

    return nil
}
