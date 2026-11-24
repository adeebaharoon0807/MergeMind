package models

import "time"

type Repository struct {
    ID        uint      `gorm:"primaryKey"`
    GitHubID  int64     `gorm:"uniqueIndex;not null"`
    Name      string    `gorm:"size:255;not null"`
    FullName  string    `gorm:"size:255;not null"`
    CreatedAt time.Time
    UpdatedAt time.Time
}

func (Repository) TableName() string {
    return "repositories"
}